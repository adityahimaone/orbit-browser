package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/adityahimaone/orbit-browser/internal/fill"
	"github.com/adityahimaone/orbit-browser/internal/mcp"
	"github.com/adityahimaone/orbit-browser/internal/profile"
)

func str(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func tool(name, desc string, readOnly bool, props map[string]any, required ...string) mcp.Tool {
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return mcp.Tool{Name: name, Description: desc, InputSchema: schema, Annotations: map[string]any{"readOnlyHint": readOnly}}
}

var sessionArg = str("Session id from session_open")

// The owner_ tools change what agents may do. In Orbit, give agents the rule "ask" or "block" for owner_*.
var ownTools = []mcp.Tool{
	tool("profile_list", "Browser profiles: level, domains, route and the accounts that login can use.", true, nil),
	tool("session_list", "Running browser sessions.", true, nil),
	tool("session_open", "Start the browser of a profile and get a session id. Saved logins are still there.", false, map[string]any{"profile": str("Profile id")}, "profile"),
	tool("session_close", "Stop a session. Cookies stay with the profile.", false, map[string]any{"session": sessionArg}, "session"),
	tool("login", "Sign in on the page that is open, with a saved account. You never see the password. Open the site's login page first.", false,
		map[string]any{"session": sessionArg, "account": str("Account id from profile_list")}, "session", "account"),
	tool("ask_human", "Ask the owner to take over, for a CAPTCHA, a second factor or a doubt. Browser tools pause until they hand back.", false,
		map[string]any{"session": sessionArg, "reason": str("What you need, in one sentence")}, "session", "reason"),
	tool("handoff_status", "Whether the owner still has the session, and what they said when they gave it back.", true, map[string]any{"session": sessionArg}, "session"),
	tool("flow_record", "Start recording your browser actions in this session as a flow.", false, map[string]any{"session": sessionArg}, "session"),
	tool("flow_save", "Save the actions since flow_record. Use login for passwords: a flow that types one is not saved.", false,
		map[string]any{"session": sessionArg, "flow": str("New flow id: small letters, digits, dashes"), "name": str("What it does")}, "session", "flow"),
	tool("flow_list", "Saved flows and their steps.", true, nil),
	tool("flow_run", "Run a saved flow again. It stops at the first step that fails and leaves the session open.", false, map[string]any{"flow": str("Flow id")}, "flow"),
	tool("watch_list", "Watched pages: when each was read and the lines that changed.", true, nil),
	tool("watch_check", "Read a watched page now.", false, map[string]any{"watch": str("Watch id")}, "watch"),
	tool("owner_flow_delete", "Delete a flow.", false, map[string]any{"flow": str("Flow id")}, "flow"),
	tool("owner_watch_save", "Create or replace a watch. It then reads the page on its own.", false,
		map[string]any{"watch": map[string]any{"type": "object", "description": "id, profile, url, every_minutes (15 or more), contains (optional: compare only lines with this text)"}}, "watch"),
	tool("owner_watch_seen", "Mark the last change of a watch as seen.", false, map[string]any{"watch": str("Watch id")}, "watch"),
	tool("owner_watch_delete", "Delete a watch.", false, map[string]any{"watch": str("Watch id")}, "watch"),
	tool("owner_allow_domain", "Let a signed-in profile open one more domain. The owner decides.", false,
		map[string]any{"profile": str("Profile id"), "domain": str("Host name, for example example.com"), "reason": str("Why it is needed")}, "profile", "domain", "reason"),
	tool("owner_profile_save", "Create or replace a profile.", false, map[string]any{"profile": map[string]any{"type": "object"}}, "profile"),
	tool("owner_profile_delete", "Delete a profile with all its logins.", false, map[string]any{"profile": str("Profile id")}, "profile"),
	tool("owner_overview", "Profiles, sessions, routes and the latest activity.", true, nil),
	tool("owner_live_url", "The address of the live view of a session, to watch or take over.", false, map[string]any{"session": sessionArg}, "session"),
	tool("owner_resume", "Hand a session back to the agent.", false, map[string]any{"session": sessionArg, "note": str("Message for the agent")}, "session"),
	tool("owner_stop_all", "Stop every session now.", false, nil),
}

// Tools lists the tools of the service and of the browser inside it.
func (s *Service) Tools(ctx context.Context) ([]mcp.Tool, error) {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	if s.list == nil {
		found, err := s.rt.Catalogue(ctx)
		if err != nil {
			return nil, errors.New("could not read the browser tools: is Docker running and the image built?")
		}
		s.list = []mcp.Tool{}
		for _, t := range found {
			if !strings.HasPrefix(t.Name, "browser_") || slices.Contains(neverTools, t.Name) {
				continue
			}
			schema := maps.Clone(t.InputSchema)
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			props := map[string]any{"session": sessionArg}
			if old, ok := schema["properties"].(map[string]any); ok {
				// A file name would choose where the container writes. Answers come back inline.
				for k, v := range old {
					if k != "filename" {
						props[k] = v
					}
				}
			}
			required := []any{"session"}
			if old, ok := schema["required"].([]any); ok {
				required = append(required, old...)
			}
			schema["properties"], schema["required"] = props, required
			delete(schema, "$schema")
			t.InputSchema = schema
			s.list = append(s.list, t)
		}
	}
	return append(slices.Clone(ownTools), s.list...), nil
}

// Call runs one tool.
func (s *Service) Call(ctx context.Context, name string, args map[string]any) mcp.Result {
	arg := func(k string) string { v, _ := args[k].(string); return v }
	e := entry{Tool: name, Session: arg("session"), Profile: arg("profile"), Host: host(args)}
	if x, _, err := s.get(e.Session); err == nil {
		e.Profile = x.profile
	}
	var r mcp.Result
	if strings.HasPrefix(name, "browser_") {
		r = s.browser(ctx, name, args)
	} else {
		v, err := s.own(ctx, name, arg, args)
		if err != nil {
			r = mcp.Fail(err.Error())
		} else {
			r = mcp.JSON(v)
		}
	}
	// Polling stays out of the log, so it does not push real actions away.
	if name != "owner_overview" && name != "profile_list" && name != "session_list" && name != "handoff_status" && name != "flow_list" && name != "watch_list" {
		e.OK = !r.IsError
		s.record(e)
	}
	return r
}

func (s *Service) browser(ctx context.Context, name string, args map[string]any) mcp.Result {
	id, _ := args["session"].(string)
	x, p, err := s.get(id)
	if err != nil {
		return mcp.Fail(err.Error())
	}
	if !toolAllowed(p.Level, name) {
		return mcp.Fail(name + " is not available on a " + string(p.Level) + " profile")
	}
	done, err := s.use(x)
	if err != nil {
		return mcp.Fail(err.Error())
	}
	defer done()
	x.call.Lock()
	defer x.call.Unlock()
	rest := maps.Clone(args)
	delete(rest, "session")
	delete(rest, "filename")
	r, err := x.tools.Call(ctx, name, rest)
	if err != nil {
		// A broken tool program can not be trusted with the next call.
		s.Close(ctx, id)
		return mcp.Fail("the browser stopped, open a new session")
	}
	note(x, name, rest, r)
	return shrink(r)
}

type sessionInfo struct {
	ID      string `json:"id"`
	Profile string `json:"profile"`
	Started int64  `json:"started"`
	Used    int64  `json:"used"`
	Waiting string `json:"waiting,omitempty"`
}

func (s *Service) snapshot() []sessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []sessionInfo{}
	for _, x := range s.sessions {
		out = append(out, sessionInfo{x.id, x.profile, x.started.Unix(), x.used.Unix(), x.waiting})
	}
	slices.SortFunc(out, func(a, b sessionInfo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// public is a profile as an agent sees it: no Bitwarden item ids.
func public(p profile.Profile) map[string]any {
	accounts := []map[string]string{}
	for _, a := range p.Accounts {
		accounts = append(accounts, map[string]string{"id": a.ID, "label": a.Label})
	}
	return map[string]any{"id": p.ID, "name": p.Name, "level": p.Level, "route": p.Route, "domains": p.Domains, "accounts": accounts}
}

func (s *Service) own(ctx context.Context, name string, arg func(string) string, args map[string]any) (any, error) {
	ok := map[string]any{"ok": true}
	switch name {
	case "profile_list":
		out := []map[string]any{}
		for _, p := range s.store.All() {
			out = append(out, public(p))
		}
		return map[string]any{"profiles": out}, nil
	case "session_list":
		return map[string]any{"sessions": s.snapshot()}, nil
	case "session_open":
		id, err := s.Open(ctx, arg("profile"))
		return map[string]any{"session": id}, err
	case "session_close":
		return ok, s.Close(ctx, arg("session"))
	case "login":
		return s.login(ctx, arg("session"), arg("account"))
	case "flow_record":
		return ok, s.recordStart(arg("session"))
	case "flow_save":
		return s.flowSave(arg("session"), arg("flow"), arg("name"))
	case "flow_list":
		return map[string]any{"flows": s.flowList()}, nil
	case "flow_run":
		return s.flowRun(ctx, arg("flow"))
	case "watch_list":
		return map[string]any{"watches": s.watchList()}, nil
	case "watch_check":
		return s.Check(ctx, arg("watch"))
	case "owner_flow_delete":
		return ok, drop[Flow](s, "flows.json", arg("flow"))
	case "owner_watch_save":
		return ok, s.watchSave(args["watch"])
	case "owner_watch_seen":
		return ok, s.editWatch(arg("watch"), func(w *Watch) { w.Unseen = false })
	case "owner_watch_delete":
		return ok, drop[Watch](s, "watches.json", arg("watch"))
	case "ask_human", "handoff_status", "owner_resume", "owner_live_url":
		x, _, err := s.get(arg("session"))
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		x.used = s.now()
		switch name {
		case "ask_human":
			reason := strings.TrimSpace(arg("reason"))
			if reason == "" {
				return nil, errors.New("say what you need")
			}
			x.waiting = reason[:min(len(reason), 300)]
			return map[string]any{"status": "waiting", "note": "The owner has been asked. Poll handoff_status."}, nil
		case "owner_resume":
			x.waiting = ""
			x.note = arg("note")
			return ok, nil
		case "owner_live_url":
			path := "live/" + x.token
			return map[string]any{"url": s.cfg.PublicURL + "/" + path + "/vnc.html?autoconnect=1&resize=scale&path=" + path + "/websockify#password=" + x.vnc}, nil
		}
		status := "yours"
		if x.waiting != "" {
			status = "waiting"
		}
		return map[string]any{"status": status, "note": x.note}, nil
	case "owner_allow_domain":
		p, found := s.store.Get(arg("profile"))
		domain := strings.ToLower(strings.TrimSpace(arg("domain")))
		if !found || !profile.Domain(domain) {
			return nil, errors.New("an existing profile and a plain host name are needed")
		}
		if !slices.Contains(p.Domains, domain) {
			p.Domains = append(p.Domains, domain)
		}
		return ok, s.save(p)
	case "owner_profile_save":
		b, err := json.Marshal(args["profile"])
		if err != nil {
			return nil, err
		}
		var p profile.Profile
		if err := json.Unmarshal(b, &p); err != nil {
			return nil, errors.New("bad profile")
		}
		if err := p.Check(s.cfg.Routes); err != nil {
			return nil, err
		}
		// A running browser keeps its old route and level, so it is stopped.
		if old, found := s.store.Get(p.ID); found && (old.Level != p.Level || old.Route != p.Route) {
			s.closeProfile(ctx, p.ID)
		}
		return ok, s.save(p)
	case "owner_profile_delete":
		s.closeProfile(ctx, arg("profile"))
		if err := s.store.Delete(arg("profile")); err != nil {
			return nil, err
		}
		s.forget(arg("profile"))
		return ok, nil
	case "owner_overview":
		routes := []string{"direct"}
		for r := range s.cfg.Routes {
			routes = append(routes, r)
		}
		slices.Sort(routes[1:])
		return map[string]any{"profiles": s.store.All(), "sessions": s.snapshot(), "routes": routes, "max_sessions": s.cfg.MaxSessions, "accounts": s.vault != nil, "activity": s.Activity(50), "flows": s.flowList(), "watches": s.watchList()}, nil
	case "owner_stop_all":
		return map[string]any{"stopped": s.CloseAll(ctx)}, nil
	}
	return nil, errors.New("unknown tool")
}

// save stores a profile and rewrites the policy that a running browser watches.
func (s *Service) save(p profile.Profile) error {
	if err := s.store.Put(p); err != nil {
		return err
	}
	_, err := s.writePolicy(p)
	return err
}

func (s *Service) closeProfile(ctx context.Context, id string) {
	for _, x := range s.snapshot() {
		if x.Profile == id {
			s.Close(ctx, x.ID)
		}
	}
}

func (s *Service) login(ctx context.Context, id, account string) (any, error) {
	x, p, err := s.get(id)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(p.Accounts, func(a profile.Account) bool { return a.ID == account })
	switch {
	case p.Level != profile.SignedIn || i < 0:
		return nil, errors.New("this profile has no such account")
	case s.vault == nil:
		return nil, errors.New("Bitwarden is not set up on the browser host")
	}
	done, err := s.use(x)
	if err != nil {
		return nil, err
	}
	defer done()
	x.call.Lock()
	defer x.call.Unlock()
	l, err := s.vault.Login(ctx, p.Accounts[i].Item)
	if err != nil {
		return nil, err
	}
	// Both the Bitwarden item and the profile must name the site.
	var domains []string
	for _, d := range l.Domains {
		if slices.ContainsFunc(p.Domains, func(a string) bool { return d == a || strings.HasSuffix(d, "."+a) }) {
			domains = append(domains, d)
		}
	}
	insecure := s.cfg.AllowPrivate
	if len(domains) == 0 {
		return nil, errors.New("the item's web address is not one of the profile's domains")
	}
	in, err := json.Marshal(fill.Request{Username: l.Username, Password: l.Password, TOTP: l.TOTP, Domains: domains, Insecure: insecure})
	if err != nil {
		return nil, err
	}
	out, err := s.rt.Fill(ctx, x.running.Name, in)
	if err != nil {
		return nil, errors.New("signing in failed")
	}
	var o fill.Outcome
	if json.Unmarshal(out, &o) != nil {
		return nil, errors.New("signing in failed")
	}
	if o.Status == "submitted" {
		note(x, "login", map[string]any{"account": account}, mcp.Result{})
	}
	return o, nil
}
