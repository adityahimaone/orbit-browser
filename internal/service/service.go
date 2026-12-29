// Package service holds the running sessions and decides what a tool call may do.
package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/adityahimaone/orbit-browser/internal/config"
	"github.com/adityahimaone/orbit-browser/internal/mcp"
	"github.com/adityahimaone/orbit-browser/internal/profile"
	"github.com/adityahimaone/orbit-browser/internal/runtime"
	"github.com/adityahimaone/orbit-browser/internal/vault"
)

// Vault reads one login.
type Vault interface {
	Login(ctx context.Context, item string) (vault.Login, error)
}

type session struct {
	id, profile string
	running     runtime.Running
	tools       runtime.Tools
	token, vnc  string
	started     time.Time

	// call serialises everything that touches the browser, sign-in included.
	call sync.Mutex
	rec  *recording // guarded by call

	// Guarded by Service.mu.
	used     time.Time
	busy     int
	waiting  string // why the agent asked for the owner; empty when it did not
	note     string // what the owner said when handing back
	watching bool   // opened to read a watched page, closed after it
}

// Service answers the MCP tools.
type Service struct {
	cfg   config.File
	store *profile.Store
	rt    runtime.Runtime
	vault Vault // nil without Bitwarden
	now   func() time.Time

	mu       sync.Mutex
	sessions map[string]*session
	opening  map[string]bool // profile ids being started
	log      sync.Mutex
	listMu   sync.Mutex
	list     []mcp.Tool // the browser tools, read once
	files    sync.Mutex // flows.json and watches.json
	checking sync.Mutex // one watched page at a time
}

// New makes a service with no running session.
func New(cfg config.File, store *profile.Store, rt runtime.Runtime, v Vault) *Service {
	return &Service{cfg: cfg, store: store, rt: rt, vault: v, now: time.Now, sessions: map[string]*session{}, opening: map[string]bool{}}
}

// What an agent may do on each level. Sandbox takes everything except the ones below.
// browser_run_code_unsafe runs outside the page, so it gets past the egress proxy.
var (
	neverTools = []string{"browser_close", "browser_install", "browser_run_code_unsafe"}
	watchTools = []string{"browser_navigate", "browser_navigate_back", "browser_snapshot", "browser_take_screenshot", "browser_wait_for", "browser_tabs", "browser_find"}
	// No tool that runs code or reads network traffic: both could read a password back.
	signedTools = append([]string{"browser_click", "browser_type", "browser_fill_form", "browser_select_option", "browser_press_key", "browser_hover", "browser_drag", "browser_handle_dialog", "browser_resize"}, watchTools...)
)

func toolAllowed(level profile.Level, name string) bool {
	switch level {
	case profile.Sandbox:
		return !slices.Contains(neverTools, name)
	case profile.SignedIn:
		return slices.Contains(signedTools, name)
	case profile.Watch:
		return slices.Contains(watchTools, name)
	}
	return false
}

func random(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Policy is the Chromium policy of one profile. It binds page loads, the egress proxy binds all traffic.
func Policy(p profile.Profile) map[string]any {
	out := map[string]any{
		"PasswordManagerEnabled": false,
		"WebRtcIPHandling":       "disable_non_proxied_udp",
		"URLBlocklist":           []string{"file://*", "chrome://settings", "chrome://password-manager", "chrome://flags", "chrome://extensions"},
		"URLAllowlist":           []string{},
	}
	// Chromium's own default may be a site that a home network filters, so searches go to Google.
	out["DefaultSearchProviderEnabled"] = true
	out["DefaultSearchProviderName"] = "Google"
	out["DefaultSearchProviderSearchURL"] = "https://www.google.com/search?q={searchTerms}"
	if p.Level == profile.SignedIn || (p.Level == profile.Watch && len(p.Domains) > 0) {
		out["URLBlocklist"] = []string{"*"}
		// The address bar draws its list with a page of its own.
		out["URLAllowlist"] = append([]string{"chrome://omnibox-popup.top-chrome"}, p.Domains...)
	}
	if p.Extension {
		out["ExtensionInstallForcelist"] = []string{"nngceckbapebfimnlniiiahkandclblb;https://clients2.google.com/service/update2/crx"}
	}
	return out
}

func (s *Service) writePolicy(p profile.Profile) (string, error) {
	dir := filepath.Join(s.store.Dir(p.ID), "policy")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(Policy(p), "", "  ")
	if err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "orbit.json"), b, 0o644)
}

// Open starts the browser of a profile.
func (s *Service) Open(ctx context.Context, id string) (string, error) {
	p, ok := s.store.Get(id)
	if !ok {
		return "", errors.New("no such profile")
	}
	if err := p.Check(s.cfg.Routes); err != nil {
		return "", err
	}
	s.mu.Lock()
	for _, x := range s.sessions {
		if x.profile == id {
			x.used, x.watching = s.now(), false
			s.mu.Unlock()
			return x.id, nil
		}
	}
	switch {
	case s.opening[id]:
		s.mu.Unlock()
		return "", errors.New("this profile is starting, try again")
	case len(s.sessions)+len(s.opening) >= s.cfg.MaxSessions:
		s.mu.Unlock()
		return "", fmt.Errorf("all %d sessions are in use: close one first", s.cfg.MaxSessions)
	}
	s.opening[id] = true
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.opening, id)
		s.mu.Unlock()
	}()

	policy, err := s.writePolicy(p)
	if err != nil {
		return "", err
	}
	data := filepath.Join(s.store.Dir(id), "data")
	if err := os.MkdirAll(data, 0o700); err != nil {
		return "", err
	}
	x := &session{id: "s-" + random(4), profile: id, token: random(24), vnc: random(4), started: s.now(), used: s.now()}
	env := map[string]string{
		"OB_SOCKS":         s.cfg.Routes[p.Route],
		"OB_BLOCKED":       strings.Join(s.cfg.Blocked, ","),
		"OB_ALLOW_PRIVATE": strings.Join(s.cfg.AllowPrivate, ","),
	}
	if p.Timezone != "" {
		env["TZ"] = p.Timezone
	}
	if p.Locale != "" {
		env["OB_LOCALE"] = p.Locale
	}
	x.running, err = s.rt.Start(ctx, runtime.Spec{Name: "ob-" + x.id, Data: data, Policy: policy, Env: env, Password: x.vnc})
	if err != nil {
		return "", err
	}
	// The tool program outlives the request that opened the session.
	x.tools, err = s.rt.Attach(context.WithoutCancel(ctx), x.running.Name)
	if err != nil {
		s.rt.Stop(context.WithoutCancel(ctx), x.running.Name)
		return "", err
	}
	s.mu.Lock()
	s.sessions[x.id] = x
	s.mu.Unlock()
	return x.id, nil
}

// Close stops one session. Its cookies stay with the profile.
func (s *Service) Close(ctx context.Context, id string) error {
	s.mu.Lock()
	x := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if x == nil {
		return errors.New("no such session")
	}
	x.tools.Close()
	return s.rt.Stop(context.WithoutCancel(ctx), x.running.Name)
}

// CloseAll is the stop button for everything.
func (s *Service) CloseAll(ctx context.Context) int {
	s.mu.Lock()
	ids := make([]string, 0, len(s.sessions))
	for id := range s.sessions {
		ids = append(ids, id)
	}
	s.mu.Unlock()
	n := 0
	for _, id := range ids {
		if s.Close(ctx, id) == nil {
			n++
		}
	}
	return n
}

// Reap closes sessions that nobody used for the idle time.
func (s *Service) Reap(ctx context.Context) {
	s.mu.Lock()
	var old []string
	for id, x := range s.sessions {
		if x.busy == 0 && x.waiting == "" && s.now().Sub(x.used) > s.cfg.Idle() {
			old = append(old, id)
		}
	}
	s.mu.Unlock()
	for _, id := range old {
		s.Close(ctx, id)
		s.record(entry{Session: id, Tool: "idle_close", OK: true})
	}
}

// Live is the noVNC address behind a live-view token.
func (s *Service) Live(token string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.sessions {
		if x.token == token {
			// Somebody is watching, so the session is not idle.
			x.used = s.now()
			return x.running.Live, true
		}
	}
	return "", false
}

func (s *Service) get(id string) (*session, profile.Profile, error) {
	s.mu.Lock()
	x := s.sessions[id]
	s.mu.Unlock()
	if x == nil {
		return nil, profile.Profile{}, errors.New("no such session: open one with session_open")
	}
	p, ok := s.store.Get(x.profile)
	if !ok {
		return nil, p, errors.New("the profile of this session was deleted")
	}
	return x, p, nil
}

// use marks a session busy for an agent, unless the owner has been asked to take over.
func (s *Service) use(x *session) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if x.waiting != "" {
		return nil, errors.New("waiting for the owner: poll handoff_status")
	}
	x.busy++
	x.used = s.now()
	return func() {
		s.mu.Lock()
		x.busy--
		x.used = s.now()
		s.mu.Unlock()
	}, nil
}

type entry struct {
	At      int64  `json:"at"`
	Session string `json:"session,omitempty"`
	Profile string `json:"profile,omitempty"`
	Tool    string `json:"tool"`
	Host    string `json:"host,omitempty"`
	OK      bool   `json:"ok"`
}

// record appends one line. It never holds what was typed or what a page showed.
func (s *Service) record(e entry) {
	e.At = s.now().Unix()
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	s.log.Lock()
	defer s.log.Unlock()
	f, err := os.OpenFile(filepath.Join(s.cfg.DataDir, "activity.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	f.Write(append(b, '\n'))
}

// Activity returns the last n lines of the log, newest last.
func (s *Service) Activity(n int) []json.RawMessage {
	s.log.Lock()
	defer s.log.Unlock()
	b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, "activity.jsonl"))
	if err != nil {
		return []json.RawMessage{}
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := []json.RawMessage{}
	for _, l := range lines {
		if json.Valid([]byte(l)) {
			out = append(out, json.RawMessage(l))
		}
	}
	return out
}

func host(args map[string]any) string {
	raw, _ := args["url"].(string)
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
