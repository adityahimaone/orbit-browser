# orbit-browser

A cloud browser that agents fully drive, on your own computer or server, controlled through
[Orbit](https://github.com/adityahimaone/orbit). It puts together Chromium, Playwright MCP,
noVNC, Tailscale and Bitwarden, and adds profiles, routes, sign-in and rules.

```
Agent -> Orbit MCP hub -> Orbit Link -> orbit-browser
                                          |- one container per running profile
                                          |- route: direct | mac | windows
                                          |- sign-in from one Bitwarden collection
                                          '- live view in your browser
```

## Set up (Mac first)

Needs Docker Desktop (or Docker Engine) and Go 1.27.

```sh
docker build -f image/Dockerfile -t orbit-browser .
go build ./cmd/orbit-browser
cp config.example.json config.json        # remove "routes" and "bitwarden" until you set them up
umask 077; echo "ORBIT_BROWSER_TOKEN=$(./orbit-browser token)" > browser.env
set -a; . ./browser.env; set +a
./orbit-browser serve -config config.json
```

Put your office domains in `blocked` in your own `config.json`, not in a file you commit.

Add it to the `servers` of this computer's Orbit Link `link.json`, and give Orbit Link the same
`ORBIT_BROWSER_TOKEN` in its environment file:

```json
{ "name": "browser", "url": "http://127.0.0.1:8750/mcp", "bearer": "ORBIT_BROWSER_TOKEN", "tools": ["*"] }
```

Then in Orbit, in the MCP hub:

1. Set the rule `browser/owner_*` to **ask**. Those tools change what agents may do.
2. Give the agent that browses access to the browser app. Careful mode asks before every change
   after an agent reads a page, which in a browser means every click: turn it off for that agent
   and rely on the profile levels below, or keep it on and approve each step.

## Profiles

| Level | Sites | Tools |
|---|---|---|
| `sandbox` | every site | all, including running scripts in the page |
| `signed-in` | only the listed domains | click and type; no scripts, no network log, no file upload |
| `watch` | the listed domains, or every site if none | open and read |

One profile keeps its cookies between sessions. Agents ask for one more domain with
`owner_allow_domain`, which you approve.

## Flows and watches

A **flow** is a recorded list of actions. An agent calls `flow_record`, does the task, then
`flow_save`. `flow_run` repeats it without a model, under the same profile rules, and stops at the
first step that fails. A flow that typed into a password or code field is not saved: sign in with
`login`, which is recorded by account id. That check goes by the field's name, so do not record
while typing anything you would not want stored.

A **watch** reads one page every 15 minutes or more and keeps the lines that changed
(`owner_watch_save`, `watch_list`). It opens its own session and waits when the profile or all
sessions are in use.

## Routes (home IP)

`deploy/routes.compose.yml` starts one userspace Tailscale node per exit computer. That computer
must advertise itself as an exit node and be approved in the Tailscale admin. A Mac needs the
App Store or Standalone app and must not sleep. When a route is down, pages fail. They never
leave through the host's own address.

## Sign-in

Use a Bitwarden collection made for agents. Put only its logins there. Log the `bw` CLI in on the
host as an account that sees only that collection, run `bw unlock`, and put `BW_SESSION` in
`browser.env`. `login` checks that the item is in the collection and that both the item and the
profile name the page's site, then types into the page. The password is never in a tool answer,
a log or Orbit.

## What this does not protect against

- A page you let an agent open can carry instructions for it. Give signed-in profiles only accounts
  made for agents, and few domains.
- The domain list limits which pages open. A script on an allowed page can still send data to other
  public hosts.
- Profile folders hold live login cookies and are not encrypted by orbit-browser. Use disk
  encryption (FileVault, BitLocker or LUKS).
- No setup can promise that a site will not detect automation, and some sites forbid it.

## Checks

`go vet ./... && go test ./...`
