# orbit-browser

Cloud browser for agents, driven through Orbit. See README.md.

- No secrets, tailnet addresses or office data in the repository.
- A secret never goes into a tool answer, a log, a process argument or an error message.
- A route that is down fails. It never falls back to another way out.
- Checks: `go vet ./... && go test ./...`, and build the image after changing `image/`.
