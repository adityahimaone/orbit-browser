// Package egress is the only way out of a browser container. It refuses blocked and
// private addresses and sends everything through the profile's route. When the route is
// down, requests fail: they never leave another way.
package egress

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Proxy is an HTTP proxy for one container.
type Proxy struct {
	// SOCKS is the route's SOCKS5 address. Empty means this host's own connection.
	SOCKS        string
	Blocked      []string
	AllowPrivate []string
	// Lookup is replaced in tests.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

var errBlocked = errors.New("blocked by orbit-browser")

var shared = netip.MustParsePrefix("100.64.0.0/10") // carrier NAT, also Tailscale

func private(a netip.Addr) bool {
	a = a.Unmap()
	return !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || shared.Contains(a)
}

// allowed returns the addresses that may be dialled for host:port.
func (p *Proxy) allowed(ctx context.Context, host, port string) ([]netip.Addr, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	for _, b := range p.Blocked {
		if host == b || strings.HasSuffix(host, "."+b) {
			return nil, errBlocked
		}
	}
	lookup := p.Lookup
	if lookup == nil {
		lookup = func(ctx context.Context, h string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", h)
		}
	}
	var addrs []netip.Addr
	if a, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{a}
	} else if addrs, err = lookup(ctx, host); err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("no address")
	}
	if slices.Contains(p.AllowPrivate, net.JoinHostPort(host, port)) {
		return addrs, nil
	}
	for _, a := range addrs {
		if private(a) {
			return nil, errBlocked
		}
	}
	return addrs, nil
}

func (p *Proxy) dial(ctx context.Context, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs, err := p.allowed(ctx, host, port)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{Timeout: 15 * time.Second}
	// A private host that the owner listed is reached directly: a route would not know it.
	if p.SOCKS == "" || slices.Contains(p.AllowPrivate, address) {
		// Dial the checked address, not the name, so a second DNS answer cannot change it.
		for _, a := range addrs {
			var c net.Conn
			if c, err = d.DialContext(ctx, "tcp", net.JoinHostPort(a.String(), port)); err == nil {
				return c, nil
			}
		}
		return nil, err
	}
	c, err := d.DialContext(ctx, "tcp", p.SOCKS)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(20 * time.Second))
	if err := connect(c, host, port); err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return c, nil
}

// connect asks a SOCKS5 server without sign-in for host:port. The name is resolved there.
func connect(c net.Conn, host, port string) error {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || len(host) > 255 {
		return errors.New("bad address")
	}
	if _, err := c.Write([]byte{5, 1, 0}); err != nil {
		return err
	}
	var hello [2]byte
	if _, err := io.ReadFull(c, hello[:]); err != nil || hello != [2]byte{5, 0} {
		return errors.New("route refused the greeting")
	}
	req := append([]byte{5, 1, 0, 3, byte(len(host))}, host...)
	if _, err := c.Write(binary.BigEndian.AppendUint16(req, uint16(n))); err != nil {
		return err
	}
	var head [4]byte
	if _, err := io.ReadFull(c, head[:]); err != nil || head[1] != 0 {
		return errors.New("route could not connect")
	}
	size := map[byte]int{1: 4, 4: 16}[head[3]]
	if head[3] == 3 {
		var l [1]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return err
		}
		size = int(l[0])
	}
	_, err = io.CopyN(io.Discard, c, int64(size+2))
	return err
}

// ServeHTTP handles CONNECT and plain proxy requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.tunnel(w, r)
		return
	}
	if r.URL.Scheme != "http" || r.URL.Host == "" {
		http.Error(w, "not a proxy request", http.StatusBadRequest)
		return
	}
	t := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) { return p.dial(ctx, addr) }}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Proxy-Authorization")
	res, err := t.RoundTrip(out)
	if err != nil {
		fail(w, err)
		return
	}
	defer res.Body.Close()
	for k, v := range res.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body)
}

func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, errBlocked) {
		http.Error(w, errBlocked.Error(), http.StatusForbidden)
		return
	}
	http.Error(w, "could not reach the site through this route", http.StatusBadGateway)
}

func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request) {
	up, err := p.dial(r.Context(), r.Host)
	if err != nil {
		fail(w, err)
		return
	}
	defer up.Close()
	down, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer down.Close()
	if _, err := down.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(up, buf); done <- struct{}{} }()
	go func() { io.Copy(down, up); done <- struct{}{} }()
	<-done
}
