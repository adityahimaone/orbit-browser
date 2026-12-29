package mcp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
)

// Server answers the tools methods.
type Server interface {
	Tools(ctx context.Context) ([]Tool, error)
	Call(ctx context.Context, name string, args map[string]any) Result
}

// Handler serves s as Streamable HTTP without sessions, behind a bearer token.
func Handler(s Server, token string) http.Handler {
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// A web page has no business here, whatever token it found.
		if r.Header.Get("Origin") != "" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var m message
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&m); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if len(m.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		out := message{JSONRPC: "2.0", ID: m.ID}
		var result any
		switch m.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]any{"name": "orbit-browser", "version": "0.1"}}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			tools, err := s.Tools(r.Context())
			if err != nil {
				out.Error = &rpcError{Code: -32603, Message: err.Error()}
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			if err := json.Unmarshal(m.Params, &p); err != nil {
				out.Error = &rpcError{Code: -32602, Message: "bad params"}
				break
			}
			result = s.Call(r.Context(), p.Name, p.Arguments)
		default:
			out.Error = &rpcError{Code: -32601, Message: "unknown method"}
		}
		if out.Error == nil {
			out.Result, _ = json.Marshal(result)
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(out)
	})
}
