package service

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adityahimaone/orbit-browser/internal/config"
	"github.com/adityahimaone/orbit-browser/internal/mcp"
	"github.com/adityahimaone/orbit-browser/internal/profile"
	"github.com/adityahimaone/orbit-browser/internal/runtime"
	"github.com/adityahimaone/orbit-browser/internal/vault"
)

type fake struct {
	called  []string
	filled  string
	stopped int
	args    map[string]any
	answer  func(string) mcp.Result
}

func (f *fake) Start(_ context.Context, s runtime.Spec) (runtime.Running, error) {
	return runtime.Running{Name: s.Name, Live: "127.0.0.1:1"}, nil
}
func (f *fake) Stop(context.Context, string) error                    { f.stopped++; return nil }
func (f *fake) Cleanup(context.Context) error                         { return nil }
func (f *fake) Attach(context.Context, string) (runtime.Tools, error) { return f, nil }
func (f *fake) Catalogue(context.Context) ([]mcp.Tool, error)         { return nil, nil }
func (f *fake) Tools(context.Context) ([]mcp.Tool, error)             { return nil, nil }
func (f *fake) Close()                                                {}
func (f *fake) Call(_ context.Context, name string, args map[string]any) (mcp.Result, error) {
	f.called = append(f.called, name)
	f.args = args
	if f.answer != nil {
		return f.answer(name), nil
	}
	return mcp.Text("done"), nil
}
func (f *fake) Fill(_ context.Context, _ string, in []byte) ([]byte, error) {
	f.filled = string(in)
	return []byte(`{"status":"submitted"}`), nil
}

type safe struct{ domain string }

func (s safe) Login(context.Context, string) (vault.Login, error) {
	return vault.Login{Username: "me", Password: "hunter2", Domains: []string{s.domain}}, nil
}

func setup(t *testing.T, v Vault) (*Service, *fake) {
	dir := t.TempDir()
	store, err := profile.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []profile.Profile{
		{ID: "play", Name: "Play", Level: profile.Sandbox, Route: "direct"},
		{ID: "shop", Name: "Shop", Level: profile.SignedIn, Route: "direct", Domains: []string{"example.com"}, Accounts: []profile.Account{{ID: "main", Item: "secret-item"}}},
		{ID: "look", Name: "Look", Level: profile.Watch, Route: "direct"},
	} {
		if err := store.Put(p); err != nil {
			t.Fatal(err)
		}
	}
	f := &fake{}
	return New(config.File{DataDir: dir, MaxSessions: 3, IdleMinutes: 30}, store, f, v), f
}

func call(s *Service, name string, kv ...string) (string, bool) {
	args := map[string]any{}
	for i := 0; i < len(kv); i += 2 {
		args[kv[i]] = kv[i+1]
	}
	r := s.Call(context.Background(), name, args)
	return r.Content[0].Text, !r.IsError
}

func open(t *testing.T, s *Service, p string) string {
	text, ok := call(s, "session_open", "profile", p)
	if !ok {
		t.Fatal(text)
	}
	var v struct{ Session string }
	json.Unmarshal([]byte(text), &v)
	return v.Session
}

func TestLevels(t *testing.T) {
	s, _ := setup(t, nil)
	play, shop, look := open(t, s, "play"), open(t, s, "shop"), open(t, s, "look")
	for _, c := range []struct {
		session, tool string
		want          bool
	}{
		{play, "browser_evaluate", true},
		{play, "browser_close", false},
		{play, "browser_run_code_unsafe", false},
		{shop, "browser_click", true},
		{shop, "browser_evaluate", false},
		{shop, "browser_run_code_unsafe", false},
		{shop, "browser_network_requests", false},
		{shop, "browser_file_upload", false},
		{look, "browser_snapshot", true},
		{look, "browser_click", false},
		{look, "browser_type", false},
	} {
		if _, ok := call(s, c.tool, "session", c.session); ok != c.want {
			t.Errorf("%s: allowed %v", c.tool, ok)
		}
	}
}

func TestLoginKeepsTheSecret(t *testing.T) {
	s, f := setup(t, safe{"example.com"})
	shop := open(t, s, "shop")
	text, ok := call(s, "login", "session", shop, "account", "main")
	if !ok || !strings.Contains(f.filled, "hunter2") {
		t.Fatalf("%s %v", text, ok)
	}
	list, _ := call(s, "profile_list")
	log, _ := os.ReadFile(filepath.Join(s.cfg.DataDir, "activity.jsonl"))
	for _, out := range []string{text, list, string(log)} {
		if strings.Contains(out, "hunter2") || strings.Contains(out, "secret-item") {
			t.Fatalf("leaked in %s", out)
		}
	}
	if _, ok := call(s, "login", "session", open(t, s, "play"), "account", "main"); ok {
		t.Fatal("a sandbox signed in")
	}
}

func TestLoginRefusesAnotherSite(t *testing.T) {
	s, f := setup(t, safe{"other.com"})
	if _, ok := call(s, "login", "session", open(t, s, "shop"), "account", "main"); ok || f.filled != "" {
		t.Fatal("filled an item of a site the profile does not allow")
	}
}

func TestHandoffPausesTheAgent(t *testing.T) {
	s, _ := setup(t, nil)
	id := open(t, s, "play")
	call(s, "ask_human", "session", id, "reason", "CAPTCHA")
	if _, ok := call(s, "browser_click", "session", id); ok {
		t.Fatal("the agent went on")
	}
	call(s, "owner_resume", "session", id, "note", "solved")
	if text, ok := call(s, "handoff_status", "session", id); !ok || !strings.Contains(text, "solved") {
		t.Fatal(text)
	}
	if _, ok := call(s, "browser_click", "session", id); !ok {
		t.Fatal("still paused")
	}
}

func TestLimitAndIdle(t *testing.T) {
	s, f := setup(t, nil)
	s.cfg.MaxSessions = 1
	a := open(t, s, "play")
	if _, ok := call(s, "session_open", "profile", "shop"); ok {
		t.Fatal("over the limit")
	}
	if open(t, s, "play") != a {
		t.Fatal("a second browser on one profile")
	}
	s.now = func() time.Time { return time.Now().Add(time.Hour) }
	s.Reap(context.Background())
	if f.stopped != 1 || len(s.snapshot()) != 0 {
		t.Fatal("idle session stayed")
	}
}

func TestAllowDomain(t *testing.T) {
	s, _ := setup(t, nil)
	if _, ok := call(s, "owner_allow_domain", "profile", "shop", "domain", "*"); ok {
		t.Fatal("a wildcard was accepted")
	}
	call(s, "owner_allow_domain", "profile", "shop", "domain", "pay.example.net")
	b, _ := os.ReadFile(filepath.Join(s.store.Dir("shop"), "policy", "orbit.json"))
	if !strings.Contains(string(b), "pay.example.net") {
		t.Fatal(string(b))
	}
}

func TestShrinkDropsContainerFiles(t *testing.T) {
	r := shrink(mcp.Text("### Snapshot r1\n- [Snapshot](tmp/out/page.yml)\n### Events\n- New console entries: tmp/out/console.log#L1\n"))
	if strings.Contains(r.Content[0].Text, "tmp/out") || !strings.Contains(r.Content[0].Text, "browser_snapshot") {
		t.Fatal(r.Content[0].Text)
	}
}
