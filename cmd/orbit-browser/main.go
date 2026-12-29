// Command orbit-browser runs the browsers that agents use.
//
//	orbit-browser serve -config config.json   on the host
//	orbit-browser token                       print a new bearer token
//	orbit-browser egress | fill | quit        inside the browser container
package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/adityahimaone/orbit-browser/internal/config"
	"github.com/adityahimaone/orbit-browser/internal/egress"
	"github.com/adityahimaone/orbit-browser/internal/fill"
	"github.com/adityahimaone/orbit-browser/internal/mcp"
	"github.com/adityahimaone/orbit-browser/internal/profile"
	"github.com/adityahimaone/orbit-browser/internal/runtime"
	"github.com/adityahimaone/orbit-browser/internal/service"
	"github.com/adityahimaone/orbit-browser/internal/vault"
)

func main() {
	log.SetFlags(0)
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve(os.Args[2:])
	case "token":
		b := make([]byte, 32)
		rand.Read(b)
		fmt.Println(base64.RawURLEncoding.EncodeToString(b))
	case "egress":
		err = proxy()
	case "fill":
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = fill.Run(ctx, "http://127.0.0.1:9222", os.Stdin, os.Stdout)
	case "quit":
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = fill.Quit(ctx, "http://127.0.0.1:9222")
	default:
		err = errors.New("usage: orbit-browser serve|token|egress|fill|quit")
	}
	if err != nil {
		log.Fatal(err)
	}
}

func list(v string) []string {
	return strings.FieldsFunc(v, func(r rune) bool { return r == ',' })
}

func proxy() error {
	p := &egress.Proxy{SOCKS: os.Getenv("OB_SOCKS"), Blocked: list(os.Getenv("OB_BLOCKED")), AllowPrivate: list(os.Getenv("OB_ALLOW_PRIVATE"))}
	s := &http.Server{Addr: "127.0.0.1:3128", Handler: p, ReadHeaderTimeout: 10 * time.Second}
	return s.ListenAndServe()
}

// live serves the noVNC page and socket of a session under /live/<token>/.
func live(svc *service.Service) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, rest, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/live/"), "/")
		addr, found := svc.Live(token)
		if !ok || !found {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		(&httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(&url.URL{Scheme: "http", Host: addr})
				p.Out.URL.Path, p.Out.URL.RawPath = "/"+rest, ""
			},
			Transport: &http.Transport{},
		}).ServeHTTP(w, r)
	})
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	path := fs.String("config", "config.json", "settings file")
	fs.Parse(args)
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	token := os.Getenv(cfg.TokenEnv)
	if len(token) < 24 {
		return fmt.Errorf("set %s to a long random token (orbit-browser token)", cfg.TokenEnv)
	}
	store, err := profile.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	rt := &runtime.Docker{Image: cfg.Image, Network: cfg.Network, Memory: cfg.Memory, Sandbox: cfg.Sandbox()}
	var v service.Vault
	if b := cfg.Bitwarden; b != nil {
		v = &vault.Bitwarden{Command: b.Command, CollectionID: b.CollectionID, SessionEnv: b.SessionEnv}
	}
	svc := service.New(cfg, store, rt, v)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := rt.Cleanup(ctx); err != nil {
		log.Print("docker: ", err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.Handler(svc, token))
	mux.Handle("/live/", live(svc))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte("ok\n")) })
	server := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				c, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				svc.CloseAll(c)
				server.Shutdown(c)
				return
			case <-t.C:
				svc.Reap(ctx)
			}
		}
	}()
	// Watched pages take seconds each, so they have a loop of their own.
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				svc.RunDue(ctx)
			}
		}
	}()
	log.Printf("orbit-browser on http://%s", cfg.Listen)
	if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	svc.CloseAll(context.Background())
	return nil
}
