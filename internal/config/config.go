// Package config reads the settings of one browser host.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// File is config.json. Secrets are never in it: it names environment variables.
type File struct {
	Listen string `json:"listen"`
	// PublicURL is where the owner's browser reaches the live view.
	PublicURL string `json:"public_url"`
	DataDir   string `json:"data_dir"`
	Image     string `json:"image"`
	Network   string `json:"network"`
	// TokenEnv names the variable that holds the MCP bearer token.
	TokenEnv string `json:"token_env"`
	// Routes maps a name to the SOCKS5 address a profile leaves through, for example
	// {"mac": "ts-mac:1055"}. "direct" always exists and needs no entry.
	Routes map[string]string `json:"routes"`
	// Blocked hosts, and all their subdomains, are never reachable from any profile.
	Blocked []string `json:"blocked"`
	// AllowPrivate lists host:port pairs in private networks that pages may reach. Empty by default.
	AllowPrivate []string `json:"allow_private"`
	MaxSessions  int      `json:"max_sessions"`
	Memory       string   `json:"memory"`
	IdleMinutes  int      `json:"idle_minutes"`
	// ChromiumSandbox keeps Chromium's own sandbox on. It needs seccomp=unconfined in Docker.
	ChromiumSandbox *bool      `json:"chromium_sandbox"`
	Bitwarden       *Bitwarden `json:"bitwarden"`
}

// Bitwarden limits the broker to one collection.
type Bitwarden struct {
	Command      string `json:"command"`
	CollectionID string `json:"collection_id"`
	SessionEnv   string `json:"session_env"`
}

var routeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// Load reads the file, fills the defaults and refuses what it does not know.
func Load(path string) (File, error) {
	c := File{
		Listen: "127.0.0.1:8750", Image: "orbit-browser:latest", Network: "orbit-browser",
		TokenEnv: "ORBIT_BROWSER_TOKEN", MaxSessions: 1, Memory: "1500m", IdleMinutes: 30,
	}
	f, err := os.Open(path)
	if err != nil {
		return c, err
	}
	defer f.Close()
	d := json.NewDecoder(f)
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.DataDir == "" {
		c.DataDir = "data"
	}
	if !filepath.IsAbs(c.DataDir) {
		abs, err := filepath.Abs(filepath.Join(filepath.Dir(path), c.DataDir))
		if err != nil {
			return c, err
		}
		c.DataDir = abs
	}
	if c.PublicURL == "" {
		c.PublicURL = "http://" + c.Listen
	}
	c.PublicURL = strings.TrimRight(c.PublicURL, "/")
	for name, addr := range c.Routes {
		if name == "direct" || !routeName.MatchString(name) || !strings.Contains(addr, ":") {
			return c, fmt.Errorf("bad route %q", name)
		}
	}
	if c.MaxSessions < 1 || c.IdleMinutes < 1 {
		return c, errors.New("max_sessions and idle_minutes must be at least 1")
	}
	if b := c.Bitwarden; b != nil {
		if b.Command == "" {
			b.Command = "bw"
		}
		if b.SessionEnv == "" {
			b.SessionEnv = "BW_SESSION"
		}
		if b.CollectionID == "" {
			return c, errors.New("bitwarden.collection_id is required: the broker reads one collection only")
		}
	}
	return c, nil
}

// Idle is how long an untouched session stays up.
func (c File) Idle() time.Duration { return time.Duration(c.IdleMinutes) * time.Minute }

// Sandbox says whether Chromium's own sandbox stays on.
func (c File) Sandbox() bool { return c.ChromiumSandbox == nil || *c.ChromiumSandbox }
