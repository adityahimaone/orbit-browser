package service

// A flow is a recorded list of browser actions that can be run again without a model.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/adityahimaone/orbit-browser/internal/fill"
	"github.com/adityahimaone/orbit-browser/internal/mcp"
)

const maxSteps = 100

// Step is one recorded tool call.
type Step struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args,omitempty"`
}

// Flow belongs to the profile it was recorded on.
type Flow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Profile string `json:"profile"`
	Steps   []Step `json:"steps"`
}

type recording struct {
	steps  []Step
	broken string // why it can not be saved
}

// The tools a recording keeps. Reading tools change nothing, so a replay does not need them.
var recorded = []string{"browser_navigate", "browser_navigate_back", "browser_click", "browser_type", "browser_fill_form", "browser_select_option", "browser_press_key", "browser_hover", "browser_drag", "browser_handle_dialog", "browser_wait_for", "browser_resize"}

// Tools that act on a page but can not be replayed.
var unrecordable = []string{"browser_evaluate", "browser_file_upload", "browser_drop", "browser_tabs", "browser_mouse_click_xy"}

// A field with one of these words in its name holds something that must not be stored.
var secretField = regexp.MustCompile(`(?i)passw|passcode|passphrase|\bpin\b|\botp\b|one.?time|\b2fa\b|token|secret|\bcvv\b|\bcvc\b|card.?number|sandi`)

var chainCalls = []string{"locator", "frameLocator", "contentFrame", "filter", "first", "last", "nth", "and", "or"}

// locator returns the element part at the start of a Playwright call, such as
// getByRole('button', { name: 'Save' }) out of getByRole(...).click().
func locator(code string) (string, string) {
	i, end := 0, 0
	for i < len(code) {
		j := i
		for j < len(code) && (code[j] >= 'a' && code[j] <= 'z' || code[j] >= 'A' && code[j] <= 'Z') {
			j++
		}
		name := code[i:j]
		if name != "contentFrame" && !strings.HasPrefix(name, "getBy") && !slices.Contains(chainCalls, name) {
			break
		}
		if j < len(code) && code[j] == '(' {
			depth, quote := 0, byte(0)
			for ; j < len(code); j++ {
				c := code[j]
				switch {
				case quote != 0:
					if c == '\\' {
						j++
					} else if c == quote {
						quote = 0
					}
				case c == '\'' || c == '"' || c == '`':
					quote = c
				case c == '(':
					depth++
				case c == ')':
					depth--
				}
				if depth == 0 && quote == 0 && c == ')' {
					j++
					break
				}
			}
		}
		end = min(j, len(code))
		if j >= len(code) || code[j] != '.' {
			break
		}
		i = j + 1
	}
	rest := ""
	if end < len(code) {
		rest = code[end:]
	}
	return code[:end], rest
}

// locators lists the elements that the answer's code acted on, one per element, in order.
func locators(r mcp.Result) []string {
	var out []string
	for _, c := range r.Content {
		_, code, ok := strings.Cut(c.Text, "```js\n")
		if !ok {
			continue
		}
		code, _, _ = strings.Cut(code, "\n```")
		for _, line := range strings.Split(code, "\n") {
			line, ok := strings.CutPrefix(strings.TrimSpace(line), "await page.")
			if !ok {
				continue
			}
			l, rest := locator(line)
			if l == "" {
				continue
			}
			// Typing then pressing Enter is two lines on the same element.
			if !strings.HasPrefix(rest, ".press(") || len(out) == 0 || out[len(out)-1] != l {
				out = append(out, l)
			}
			if to, ok := strings.CutPrefix(rest, ".dragTo(page."); ok {
				l, _ = locator(to)
				out = append(out, l)
			}
		}
	}
	return out
}

// step turns one finished call into a step, with element references replaced by locators.
func step(tool string, args map[string]any, r mcp.Result) (Step, error) {
	var copied map[string]any
	b, err := json.Marshal(args)
	if err == nil {
		err = json.Unmarshal(b, &copied)
	}
	if err != nil {
		return Step{}, err
	}
	delete(copied, "session")
	delete(copied, "filename")
	// The places in the arguments that name an element.
	type place struct {
		m   map[string]any
		key string
	}
	var places []place
	for _, k := range []string{"target", "startTarget", "endTarget"} {
		if _, ok := copied[k].(string); ok {
			places = append(places, place{copied, k})
		}
	}
	if fields, ok := copied["fields"].([]any); ok {
		for _, f := range fields {
			if m, ok := f.(map[string]any); ok {
				places = append(places, place{m, "target"})
			}
		}
	}
	if len(places) == 0 {
		return Step{tool, copied}, nil
	}
	found := locators(r)
	if len(found) != len(places) {
		return Step{}, errors.New("could not tell which element " + tool + " used")
	}
	typed := tool == "browser_type" || tool == "browser_fill_form"
	for i, p := range places {
		name, _ := p.m["name"].(string)
		element, _ := p.m["element"].(string)
		if typed && secretField.MatchString(found[i]+" "+name+" "+element) {
			return Step{}, errors.New("something was typed into a password or code field: use login for that")
		}
		p.m[p.key] = found[i]
	}
	return Step{tool, copied}, nil
}

// note adds a finished call to the session's recording, if there is one. The caller holds x.call.
func note(x *session, tool string, args map[string]any, r mcp.Result) {
	rec := x.rec
	if rec == nil || rec.broken != "" || r.IsError {
		return
	}
	if action, _ := args["action"].(string); tool == "browser_tabs" && action == "list" {
		return
	}
	if slices.Contains(unrecordable, tool) {
		rec.broken = tool + " can not be replayed"
		return
	}
	if tool != "login" && !slices.Contains(recorded, tool) {
		return
	}
	st, err := step(tool, args, r)
	switch {
	case err != nil:
		rec.broken = err.Error()
	case len(rec.steps) >= maxSteps:
		rec.broken = fmt.Sprintf("more than %d steps", maxSteps)
	default:
		rec.steps = append(rec.steps, st)
	}
}

func (s *Service) flows() map[string]Flow {
	out := map[string]Flow{}
	s.load("flows.json", &out)
	return out
}

// flowList is the flows as anyone may see them: what each step does, never what it types.
func (s *Service) flowList() []map[string]any {
	all := s.flows()
	out := []map[string]any{}
	for _, id := range slices.Sorted(maps.Keys(all)) {
		f := all[id]
		steps := []string{}
		for _, st := range f.Steps {
			line := strings.TrimPrefix(st.Tool, "browser_")
			for _, k := range []string{"url", "target", "account", "key"} {
				if v, ok := st.Args[k].(string); ok {
					line += " " + v
				}
			}
			steps = append(steps, line)
		}
		out = append(out, map[string]any{"id": f.ID, "name": f.Name, "profile": f.Profile, "steps": steps})
	}
	return out
}

func (s *Service) recordStart(id string) error {
	x, _, err := s.get(id)
	if err != nil {
		return err
	}
	x.call.Lock()
	defer x.call.Unlock()
	x.rec = &recording{}
	return nil
}

func (s *Service) flowSave(id, flow, name string) (any, error) {
	x, _, err := s.get(id)
	if err != nil {
		return nil, err
	}
	x.call.Lock()
	defer x.call.Unlock()
	switch {
	case x.rec == nil:
		return nil, errors.New("nothing is being recorded: call flow_record first")
	case x.rec.broken != "":
		why := x.rec.broken
		x.rec = nil
		return nil, errors.New("not saved, " + why)
	case len(x.rec.steps) == 0:
		return nil, errors.New("nothing was recorded yet")
	case !slug.MatchString(flow):
		return nil, errors.New("the id needs small letters, digits and dashes")
	}
	f := Flow{ID: flow, Name: strings.TrimSpace(name), Profile: x.profile, Steps: x.rec.steps}
	if f.Name == "" {
		f.Name = f.ID
	}
	s.files.Lock()
	defer s.files.Unlock()
	all := s.flows()
	if old, ok := all[flow]; ok && old.Profile != x.profile {
		return nil, errors.New("another profile has a flow with this id")
	}
	all[flow] = f
	if err := s.write("flows.json", all); err != nil {
		return nil, err
	}
	x.rec = nil
	return map[string]any{"flow": f.ID, "steps": len(f.Steps)}, nil
}

// flowRun replays a flow. Every step passes the same level and handoff rules as a live call.
func (s *Service) flowRun(ctx context.Context, id string) (any, error) {
	f, ok := s.flows()[id]
	if !ok {
		return nil, errors.New("no such flow")
	}
	session, err := s.Open(ctx, f.Profile)
	if err != nil {
		return nil, err
	}
	for i, st := range f.Steps {
		args := maps.Clone(st.Args)
		if args == nil {
			args = map[string]any{}
		}
		args["session"] = session
		var failed string
		if st.Tool == "login" {
			account, _ := args["account"].(string)
			if out, err := s.login(ctx, session, account); err != nil {
				failed = err.Error()
			} else if o, ok := out.(fill.Outcome); !ok || o.Status != "submitted" {
				failed = "signing in stopped: " + o.Status
			}
		} else if r := s.browser(ctx, st.Tool, args); r.IsError && len(r.Content) > 0 {
			failed = r.Content[0].Text
		}
		if failed != "" {
			return map[string]any{"session": session, "done": i, "total": len(f.Steps), "failed_at": st.Tool, "error": failed}, nil
		}
	}
	return map[string]any{"session": session, "done": len(f.Steps), "total": len(f.Steps)}, nil
}
