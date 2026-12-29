// Package vault reads single logins from one Bitwarden collection with the bw program.
package vault

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
)

// Login is what the broker needs. It must never reach a log or a tool answer.
type Login struct {
	Username string   `json:"username"`
	Password string   `json:"password"`
	TOTP     string   `json:"totp,omitempty"`
	Domains  []string `json:"domains"`
}

// Bitwarden runs the bw command.
type Bitwarden struct {
	Command, CollectionID, SessionEnv string
	// Run is replaced in tests.
	Run func(ctx context.Context, args ...string) ([]byte, error)
}

func (b *Bitwarden) run(ctx context.Context, args ...string) ([]byte, error) {
	if b.Run != nil {
		return b.Run(ctx, args...)
	}
	key := os.Getenv(b.SessionEnv)
	if key == "" {
		return nil, errors.New("the vault is locked on the browser host")
	}
	cmd := exec.CommandContext(ctx, b.Command, append(args, "--nointeraction")...)
	cmd.Env = append(os.Environ(), "BW_SESSION="+key)
	out, err := cmd.Output()
	if err != nil {
		// The output of bw can hold vault data, so none of it is passed on.
		return nil, errors.New("bw could not read the item")
	}
	return out, nil
}

// Login reads one item. An item outside the agents' collection is refused.
func (b *Bitwarden) Login(ctx context.Context, item string) (Login, error) {
	var l Login
	if item == "" || strings.HasPrefix(item, "-") {
		return l, errors.New("bad item id")
	}
	out, err := b.run(ctx, "get", "item", item)
	if err != nil {
		return l, err
	}
	var v struct {
		ID          string   `json:"id"`
		Collections []string `json:"collectionIds"`
		Login       *struct {
			Username string `json:"username"`
			Password string `json:"password"`
			TOTP     string `json:"totp"`
			URIs     []struct {
				URI string `json:"uri"`
			} `json:"uris"`
		} `json:"login"`
	}
	if json.Unmarshal(out, &v) != nil || v.Login == nil || v.ID != item {
		return l, errors.New("that item is not a login")
	}
	if !slices.Contains(v.Collections, b.CollectionID) {
		return l, errors.New("that item is not in the collection for agents")
	}
	for _, u := range v.Login.URIs {
		raw := u.URI
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		if p, err := url.Parse(raw); err == nil && p.Hostname() != "" {
			l.Domains = append(l.Domains, strings.ToLower(p.Hostname()))
		}
	}
	if len(l.Domains) == 0 {
		return l, errors.New("the item has no web address")
	}
	l.Username, l.Password = v.Login.Username, v.Login.Password
	if v.Login.TOTP != "" {
		code, err := b.run(ctx, "get", "totp", item)
		if err != nil {
			return l, err
		}
		l.TOTP = strings.TrimSpace(string(code))
	}
	return l, nil
}
