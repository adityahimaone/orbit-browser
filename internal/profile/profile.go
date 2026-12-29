// Package profile holds the saved browser identities and what each one may do.
package profile

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Level says how far an agent may go with a profile.
type Level string

const (
	Sandbox  Level = "sandbox"   // no accounts, every site, every tool
	SignedIn Level = "signed-in" // accounts, only the listed domains, no tool that runs code
	Watch    Level = "watch"     // open and read only
)

// Account points at one Bitwarden item. The password never lives here.
type Account struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Item  string `json:"item"`
}

// Profile is one saved identity: its cookies live in the folder of the same name.
type Profile struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Level    Level     `json:"level"`
	Route    string    `json:"route"`
	Domains  []string  `json:"domains,omitempty"`
	Timezone string    `json:"timezone,omitempty"`
	Locale   string    `json:"locale,omitempty"`
	Accounts []Account `json:"accounts,omitempty"`
	// Extension installs the Bitwarden extension for the owner's own use in the live view.
	Extension bool `json:"extension,omitempty"`
}

var (
	idRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
	zoneRe   = regexp.MustCompile(`^[A-Za-z0-9_+\-]+(/[A-Za-z0-9_+\-]+){0,2}$`)
	localeRe = regexp.MustCompile(`^[a-z]{2,3}(-[A-Z]{2})?$`)
)

// Domain reports whether s is a plain host name.
func Domain(s string) bool { return len(s) <= 253 && domainRe.MatchString(s) }

// Check refuses a profile that would not behave as its level promises.
func (p *Profile) Check(routes map[string]string) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Route == "" {
		p.Route = "direct"
	}
	switch {
	case !idRe.MatchString(p.ID):
		return errors.New("id must be lower case letters, digits and dashes")
	case p.Name == "" || len(p.Name) > 80:
		return errors.New("name is required, at most 80 bytes")
	case p.Level != Sandbox && p.Level != SignedIn && p.Level != Watch:
		return errors.New("level must be sandbox, signed-in or watch")
	case p.Route != "direct" && routes[p.Route] == "":
		return errors.New("unknown route")
	case p.Level == SignedIn && len(p.Domains) == 0:
		return errors.New("a signed-in profile needs at least one domain")
	case p.Level != SignedIn && len(p.Accounts) > 0:
		return errors.New("only a signed-in profile has accounts")
	case p.Timezone != "" && !zoneRe.MatchString(p.Timezone):
		return errors.New("bad timezone")
	case p.Locale != "" && !localeRe.MatchString(p.Locale):
		return errors.New("bad locale")
	}
	for _, d := range p.Domains {
		if !Domain(d) {
			return errors.New("domains are plain host names such as example.com")
		}
	}
	for _, a := range p.Accounts {
		if !idRe.MatchString(a.ID) || a.Item == "" {
			return errors.New("an account needs an id and a Bitwarden item id")
		}
	}
	return nil
}

// Store keeps the profiles in one JSON file.
type Store struct {
	mu   sync.Mutex
	dir  string
	list []Profile
}

// Open reads the store under dir, or starts an empty one.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o700); err != nil {
		return nil, err
	}
	s := &Store{dir: dir}
	b, err := os.ReadFile(s.file())
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(b, &s.list)
}

func (s *Store) file() string { return filepath.Join(s.dir, "profiles.json") }

// Dir is the folder that belongs to one profile.
func (s *Store) Dir(id string) string { return filepath.Join(s.dir, "profiles", id) }

// All returns a copy of the profiles.
func (s *Store) All() []Profile {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.list)
}

// Get returns one profile.
func (s *Store) Get(id string) (Profile, bool) {
	for _, p := range s.All() {
		if p.ID == id {
			p.Domains = slices.Clone(p.Domains)
			return p, true
		}
	}
	return Profile{}, false
}

// Put adds or replaces a checked profile.
func (s *Store) Put(p Profile) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.Clone(s.list)
	if i := slices.IndexFunc(next, func(q Profile) bool { return q.ID == p.ID }); i >= 0 {
		next[i] = p
	} else {
		next = append(next, p)
	}
	return s.save(next)
}

// Delete removes a profile and everything it was signed in to.
func (s *Store) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.list), func(p Profile) bool { return p.ID == id })
	if len(next) == len(s.list) {
		return errors.New("no such profile")
	}
	if err := s.save(next); err != nil {
		return err
	}
	return os.RemoveAll(s.Dir(id))
}

func (s *Store) save(next []Profile) error {
	b, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.file() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.file()); err != nil {
		return err
	}
	s.list = next
	return nil
}
