package service

// A watch reads one page now and then and notes what changed, without a model.

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	minEvery   = 15   // minutes
	maxWatched = 2000 // lines of a page kept to compare with
	maxShown   = 10   // changed lines in an answer
	maxWatches = 50
)

// Watch is what to read and how often, with what the last reading found.
type Watch struct {
	ID       string `json:"id"`
	Profile  string `json:"profile"`
	URL      string `json:"url"`
	Every    int    `json:"every_minutes"`
	Contains string `json:"contains,omitempty"` // keep only lines with this text

	Checked int64    `json:"checked,omitempty"`
	Changed int64    `json:"changed,omitempty"`
	Unseen  bool     `json:"unseen,omitempty"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
	Error   string   `json:"error,omitempty"`
	Lines   []string `json:"lines,omitempty"`
	Read    bool     `json:"read,omitempty"` // a first reading exists
}

var slug = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// load reads one of the service's own files. A missing file leaves v as it is.
func (s *Service) load(name string, v any) {
	if b, err := os.ReadFile(filepath.Join(s.cfg.DataDir, name)); err == nil {
		json.Unmarshal(b, v)
	}
}

// write replaces one of the service's own files. The caller holds s.files.
func (s *Service) write(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(s.cfg.DataDir, name)
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func (s *Service) watches() map[string]Watch {
	out := map[string]Watch{}
	s.load("watches.json", &out)
	return out
}

// watchList leaves out the stored page text.
func (s *Service) watchList() []Watch {
	all := s.watches()
	out := []Watch{}
	for _, id := range slices.Sorted(maps.Keys(all)) {
		w := all[id]
		w.Lines = nil
		out = append(out, w)
	}
	return out
}

// editWatch changes one stored watch, if it still exists.
func (s *Service) editWatch(id string, edit func(*Watch)) error {
	s.files.Lock()
	defer s.files.Unlock()
	all := s.watches()
	w, ok := all[id]
	if !ok {
		return errors.New("no such watch")
	}
	edit(&w)
	all[id] = w
	return s.write("watches.json", all)
}

func (s *Service) watchSave(in any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	var w Watch
	if err := json.Unmarshal(b, &w); err != nil {
		return errors.New("bad watch")
	}
	u, err := url.Parse(w.URL)
	_, found := s.store.Get(w.Profile)
	switch {
	case !slug.MatchString(w.ID):
		return errors.New("the id needs small letters, digits and dashes")
	case !found:
		return errors.New("no such profile")
	case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil:
		return errors.New("the url needs to be a plain http or https address")
	case w.Every < minEvery || w.Every > 7*24*60:
		return errors.New("every_minutes is between 15 and 10080")
	}
	s.files.Lock()
	defer s.files.Unlock()
	all := s.watches()
	if _, ok := all[w.ID]; !ok && len(all) >= maxWatches {
		return errors.New("too many watches")
	}
	// Only the settings come from the caller.
	all[w.ID] = Watch{ID: w.ID, Profile: w.Profile, URL: w.URL, Every: w.Every, Contains: w.Contains}
	return s.write("watches.json", all)
}

// Marks in a snapshot that move although the page did not change.
var marks = regexp.MustCompile(` \[(ref=\w+|active|cursor=\w+)\]`)

func pageLines(snapshot, contains string) []string {
	_, body, ok := strings.Cut(snapshot, "```yaml\n")
	if !ok {
		return nil
	}
	body, _, _ = strings.Cut(body, "\n```")
	out := []string{}
	for _, l := range strings.Split(body, "\n") {
		l = strings.TrimSpace(marks.ReplaceAllString(l, ""))
		if l != "" && strings.Contains(strings.ToLower(l), strings.ToLower(contains)) && len(out) < maxWatched {
			out = append(out, l[:min(len(l), 300)])
		}
	}
	return out
}

// only lists the lines of a that b does not have, counting repeats.
func only(a, b []string) []string {
	have := map[string]int{}
	for _, l := range b {
		have[l]++
	}
	var out []string
	for _, l := range a {
		if have[l] > 0 {
			have[l]--
		} else {
			out = append(out, l)
		}
	}
	return out
}

var errBusy = errors.New("the browser is in use, it is read later")

// read opens a session of its own, so it never moves a page that an agent is on.
func (s *Service) read(ctx context.Context, w Watch) ([]string, error) {
	for _, x := range s.snapshot() {
		if x.Profile == w.Profile {
			return nil, errBusy
		}
	}
	if len(s.snapshot()) >= s.cfg.MaxSessions {
		return nil, errBusy
	}
	id, err := s.Open(ctx, w.Profile)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if x := s.sessions[id]; x != nil {
		x.watching = true
	}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		x := s.sessions[id]
		// An agent that opened the profile meanwhile keeps the session.
		mine := x != nil && x.watching
		s.mu.Unlock()
		if mine {
			s.Close(context.WithoutCancel(ctx), id)
		}
	}()
	var text string
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"browser_navigate", map[string]any{"url": w.URL}},
		{"browser_wait_for", map[string]any{"time": 3}},
		{"browser_snapshot", map[string]any{}},
	} {
		c.args["session"] = id
		r := s.browser(ctx, c.tool, c.args)
		if len(r.Content) > 0 {
			text = r.Content[0].Text
		}
		if r.IsError {
			return nil, errors.New("the page did not load")
		}
	}
	lines := pageLines(text, w.Contains)
	if lines == nil {
		return nil, errors.New("the page could not be read")
	}
	return lines, nil
}

// Check reads one watched page and records what changed.
func (s *Service) Check(ctx context.Context, id string) (Watch, error) {
	s.checking.Lock()
	defer s.checking.Unlock()
	w, ok := s.watches()[id]
	if !ok {
		return w, errors.New("no such watch")
	}
	lines, err := s.read(ctx, w)
	if errors.Is(err, errBusy) {
		return w, err
	}
	now := s.now().Unix()
	saved := s.editWatch(id, func(c *Watch) {
		// The settings changed while the page was read.
		if c.URL != w.URL || c.Profile != w.Profile || c.Contains != w.Contains {
			return
		}
		c.Checked, c.Error = now, ""
		if err != nil {
			c.Error = err.Error()
			return
		}
		added, removed := only(lines, c.Lines), only(c.Lines, lines)
		if c.Read && len(added)+len(removed) > 0 {
			c.Changed, c.Unseen = now, true
			c.Added, c.Removed = added[:min(len(added), maxShown)], removed[:min(len(removed), maxShown)]
		}
		c.Read, c.Lines = true, lines
	})
	if saved != nil {
		return w, saved
	}
	w = s.watches()[id]
	w.Lines = nil
	return w, nil
}

// RunDue reads the watched pages whose time has come, one after another.
func (s *Service) RunDue(ctx context.Context) {
	for _, w := range s.watchList() {
		if ctx.Err() != nil {
			return
		}
		if s.now().Unix()-w.Checked >= int64(w.Every)*60 {
			if _, err := s.Check(ctx, w.ID); err == nil {
				s.record(entry{Tool: "watch_check", Profile: w.Profile, Host: host(map[string]any{"url": w.URL}), OK: true})
			}
		}
	}
}

// forget drops the flows and watches of a deleted profile.
func (s *Service) forget(profile string) {
	s.files.Lock()
	defer s.files.Unlock()
	flows, watches := s.flows(), s.watches()
	maps.DeleteFunc(flows, func(_ string, f Flow) bool { return f.Profile == profile })
	maps.DeleteFunc(watches, func(_ string, w Watch) bool { return w.Profile == profile })
	s.write("flows.json", flows)
	s.write("watches.json", watches)
}

// drop removes one entry of flows.json or watches.json.
func drop[T any](s *Service, file, id string) error {
	s.files.Lock()
	defer s.files.Unlock()
	all := map[string]T{}
	s.load(file, &all)
	if _, ok := all[id]; !ok {
		return errors.New("nothing has this id")
	}
	delete(all, id)
	return s.write(file, all)
}
