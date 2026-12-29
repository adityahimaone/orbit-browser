package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/adityahimaone/orbit-browser/internal/mcp"
)

func ran(code string) mcp.Result {
	return mcp.Text("### Ran Playwright code\n```js\n" + code + "\n```\n")
}

func TestLocators(t *testing.T) {
	for code, want := range map[string]string{
		`await page.getByRole('button', { name: 'Save' }).click();`:                         `getByRole('button', { name: 'Save' })`,
		`await page.getByRole('link', { name: 'a ).click( \' b' }).first().click();`:        `getByRole('link', { name: 'a ).click( \' b' }).first()`,
		"await page.locator('iframe').contentFrame().getByText('x').hover();":               `locator('iframe').contentFrame().getByText('x')`,
		"await page.getByLabel('Q').fill('a');\nawait page.getByLabel('Q').press('Enter');": `getByLabel('Q')`,
		`await page.getByText('a').dragTo(page.getByText('b'));`:                            `getByText('a')|getByText('b')`,
		`await page.goto('https://example.com');`:                                           ``,
	} {
		if got := strings.Join(locators(ran(code)), "|"); got != want {
			t.Errorf("%s: %q", code, got)
		}
	}
}

func TestFlows(t *testing.T) {
	s, f := setup(t, nil)
	play := open(t, s, "play")
	f.answer = func(name string) mcp.Result {
		if name == "browser_click" {
			return ran(`await page.getByRole('button', { name: 'Save' }).click();`)
		}
		return mcp.Text("done")
	}
	call(s, "flow_record", "session", play)
	call(s, "browser_navigate", "session", play, "url", "https://example.com")
	call(s, "browser_snapshot", "session", play)
	call(s, "browser_click", "session", play, "target", "e7")
	if text, ok := call(s, "flow_save", "session", play, "flow", "save-it"); !ok {
		t.Fatal(text)
	}
	f.called = nil
	text, ok := call(s, "flow_run", "flow", "save-it")
	if !ok || !strings.Contains(text, `"done":2`) {
		t.Fatal(text)
	}
	if got := strings.Join(f.called, " "); got != "browser_navigate browser_click" {
		t.Error(got)
	}
	if f.args["target"] != `getByRole('button', { name: 'Save' })` {
		t.Error(f.args)
	}
}

func TestFlowNeverKeepsAPassword(t *testing.T) {
	s, f := setup(t, nil)
	play := open(t, s, "play")
	f.answer = func(string) mcp.Result { return ran(`await page.getByLabel('Password').fill('hunter2');`) }
	call(s, "flow_record", "session", play)
	call(s, "browser_type", "session", play, "target", "e6", "text", "hunter2")
	if _, ok := call(s, "flow_save", "session", play, "flow", "x"); ok {
		t.Fatal("saved")
	}
	if list, _ := call(s, "flow_list"); strings.Contains(list, "hunter2") {
		t.Fatal(list)
	}
}

func TestWatch(t *testing.T) {
	s, f := setup(t, nil)
	now := time.Unix(1_000_000, 0)
	s.now = func() time.Time { return now }
	price := "10"
	f.answer = func(name string) mcp.Result {
		return mcp.Text("### Snapshot\n```yaml\n- generic [active] [ref=e1]:\n  - text: Price " + price + "\n```")
	}
	w := map[string]any{"id": "price", "profile": "look", "url": "https://example.com", "every_minutes": 15}
	if r := s.Call(context.Background(), "owner_watch_save", map[string]any{"watch": w}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	s.RunDue(context.Background())
	if got := s.watchList()[0]; got.Unseen || got.Error != "" || got.Checked == 0 {
		t.Fatal(got)
	}
	price = "12"
	now = now.Add(16 * time.Minute)
	s.RunDue(context.Background())
	got := s.watchList()[0]
	if !got.Unseen || strings.Join(got.Added, "") != "- text: Price 12" || strings.Join(got.Removed, "") != "- text: Price 10" {
		t.Fatal(got)
	}
	if len(s.snapshot()) != 0 {
		t.Error("session left open")
	}
	// A page that an agent is on is left alone.
	open(t, s, "look")
	if text, ok := call(s, "watch_check", "watch", "price"); ok {
		t.Error(text)
	}
	call(s, "owner_profile_delete", "profile", "look")
	if len(s.watchList()) != 0 {
		t.Error("watch kept")
	}
}
