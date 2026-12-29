// Package fill signs in on the current page. It runs inside the browser container, so the
// secret travels from the host over stdin and into the page, and nowhere else.
package fill

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Request is what the host sends.
type Request struct {
	Username string   `json:"username"`
	Password string   `json:"password"`
	TOTP     string   `json:"totp,omitempty"`
	Domains  []string `json:"domains"`
	// Insecure lists hosts where plain HTTP is accepted. Only for hosts the owner listed.
	Insecure []string `json:"insecure,omitempty"`
}

// Outcome is all that goes back.
type Outcome struct {
	Status string `json:"status"`
}

// Matches says whether a page may receive a login saved for these domains.
func Matches(page string, r Request) bool {
	u, err := url.Parse(page)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && contains(r.Insecure, u.Host)) {
		return false
	}
	for _, d := range r.Domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// focus picks the next field to fill, focuses it and empties it. It checks the address in
// the same step, so a page that moved in between gets nothing.
const focus = `((kind, host) => {
  if (location.host !== host) return 'moved'
  const seen = (e) => !e.disabled && !e.readOnly && e.getClientRects().length > 0
  const all = [...document.querySelectorAll('input')].filter(seen)
  const password = all.find((e) => e.type === 'password')
  const code = all.find((e) => e.autocomplete === 'one-time-code' || /otp|totp|2fa|mfa/i.test(e.name + ' ' + e.id))
  const named = all.filter((e) => ['text', 'email', 'tel'].includes(e.type))
  const username = named.find((e) => /user|email|login|account/i.test(e.autocomplete + ' ' + e.name + ' ' + e.id)) || (password && named[0])
  const field = { username, password, code }[kind]
  if (!field) return 'none'
  field.focus()
  field.select()
  return 'ok'
})`

const clear = `(() => { for (const e of document.querySelectorAll('input[type=password]')) e.value = '' })()`

type page struct {
	c    *websocket.Conn
	next int
}

func (p *page) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.next++
	id := p.next
	b, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := p.c.Write(ctx, websocket.MessageText, b); err != nil {
		return nil, err
	}
	for {
		_, data, err := p.c.Read(ctx)
		if err != nil {
			return nil, err
		}
		var m struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *struct{}       `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil || m.ID != id {
			continue
		}
		if m.Error != nil {
			return nil, errors.New("the browser refused " + method)
		}
		return m.Result, nil
	}
}

func (p *page) eval(ctx context.Context, expression string) (string, error) {
	out, err := p.call(ctx, "Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true})
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	return r.Result.Value, json.Unmarshal(out, &r)
}

// enter types a value as real input and presses Enter.
func (p *page) enter(ctx context.Context, value string, submit bool) error {
	if _, err := p.call(ctx, "Input.insertText", map[string]any{"text": value}); err != nil {
		return err
	}
	if !submit {
		return nil
	}
	key := map[string]any{"type": "keyDown", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"}
	if _, err := p.call(ctx, "Input.dispatchKeyEvent", key); err != nil {
		return err
	}
	_, err := p.call(ctx, "Input.dispatchKeyEvent", map[string]any{"type": "keyUp", "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13})
	return err
}

// Quit closes the browser the way its own menu does, so cookies and storage reach the disk.
func Quit(ctx context.Context, debug string) error {
	var v struct {
		Socket string `json:"webSocketDebuggerUrl"`
	}
	if err := getJSON(ctx, debug+"/json/version", &v); err != nil {
		return err
	}
	c, _, err := websocket.Dial(ctx, v.Socket, nil)
	if err != nil {
		return err
	}
	defer c.CloseNow()
	if _, err := (&page{c: c}).call(ctx, "Browser.close", map[string]any{}); err != nil {
		return err
	}
	// The socket ends when the browser is gone.
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return nil
		}
	}
}

func getJSON(ctx context.Context, address string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(res.Body).Decode(out)
}

// Run reads a Request from in, signs in on the first matching tab and writes an Outcome.
func Run(ctx context.Context, debug string, in io.Reader, out io.Writer) error {
	var r Request
	if err := json.NewDecoder(io.LimitReader(in, 1<<16)).Decode(&r); err != nil {
		return errors.New("bad request")
	}
	status, err := signIn(ctx, debug, r)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(Outcome{Status: status})
}

func signIn(ctx context.Context, debug string, r Request) (string, error) {
	var targets []struct {
		Type   string `json:"type"`
		URL    string `json:"url"`
		Socket string `json:"webSocketDebuggerUrl"`
	}
	if err := getJSON(ctx, debug+"/json/list", &targets); err != nil {
		return "", err
	}
	for _, t := range targets {
		if t.Type != "page" || !Matches(t.URL, r) {
			continue
		}
		u, _ := url.Parse(t.URL)
		c, _, err := websocket.Dial(ctx, t.Socket, nil)
		if err != nil {
			return "", err
		}
		defer c.CloseNow()
		c.SetReadLimit(4 << 20)
		return fillPage(ctx, &page{c: c}, u.Host, r)
	}
	return "no_matching_page", nil
}

func fillPage(ctx context.Context, p *page, host string, r Request) (string, error) {
	h, _ := json.Marshal(host)
	at := func(kind string) (bool, error) {
		v, err := p.eval(ctx, focus+`("`+kind+`", `+string(h)+`)`)
		if v == "moved" {
			return false, errors.New("the page moved while signing in")
		}
		return v == "ok", err
	}
	wait := func() {
		select {
		case <-ctx.Done():
		case <-time.After(2500 * time.Millisecond):
		}
	}
	hasPassword, err := at("password")
	if err != nil {
		return "", err
	}
	typedUser := false
	if ok, err := at("username"); err != nil {
		return "", err
	} else if ok {
		// With no password field yet, this is the first of two steps.
		if err := p.enter(ctx, r.Username, !hasPassword); err != nil {
			return "", err
		}
		typedUser = true
		if !hasPassword {
			wait()
		}
	}
	if ok, err := at("password"); err != nil {
		return "", err
	} else if ok {
		if err := p.enter(ctx, r.Password, true); err != nil {
			return "", err
		}
		wait()
		// Whatever stayed on screen is emptied, so no later snapshot can show it.
		if _, err := p.eval(ctx, clear); err != nil {
			return "", err
		}
	} else if typedUser {
		return "username_sent_password_field_not_found", nil
	}
	if r.TOTP != "" {
		if ok, err := at("code"); err == nil && ok {
			if err := p.enter(ctx, r.TOTP, true); err != nil {
				return "", err
			}
			return "submitted", nil
		}
	}
	if !hasPassword && !typedUser {
		return "no_login_form", nil
	}
	return "submitted", nil
}
