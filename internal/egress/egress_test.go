package egress

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"
)

func get(t *testing.T, p *Proxy, target string) (int, string) {
	t.Helper()
	s := httptest.NewServer(p)
	defer s.Close()
	u, _ := url.Parse(s.URL)
	c := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
	res, err := c.Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func resolves(ip string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(ip)}, nil }
}

func TestRefuses(t *testing.T) {
	p := &Proxy{Blocked: []string{"office.test"}, Lookup: resolves("93.184.216.34")}
	for _, u := range []string{"http://office.test/", "http://git.office.test/", "http://127.0.0.1:9222/json", "http://169.254.169.254/", "http://[::1]/", "http://100.64.0.9/", "http://10.0.0.1/"} {
		if code, _ := get(t, p, u); code != http.StatusForbidden {
			t.Errorf("%s: %d", u, code)
		}
	}
	// A public name that answers with a private address is refused too.
	if code, _ := get(t, &Proxy{Lookup: resolves("192.168.1.1")}, "http://rebind.test/"); code != http.StatusForbidden {
		t.Errorf("rebinding: %d", code)
	}
}

func TestAllowPrivate(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "hello") }))
	defer site.Close()
	host := site.Listener.Addr().String()
	if code, body := get(t, &Proxy{AllowPrivate: []string{host}}, site.URL); code != 200 || body != "hello" {
		t.Fatalf("%d %q", code, body)
	}
}

// A route that is down must fail, never fall back to the direct connection.
func TestRouteDownFailsClosed(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := l.Addr().String()
	l.Close()
	if code, _ := get(t, &Proxy{SOCKS: dead, Lookup: resolves("93.184.216.34")}, "http://example.test/"); code != http.StatusBadGateway {
		t.Fatalf("%d", code)
	}
}

// The request leaves through the SOCKS5 server, with the name resolved on that side.
func TestThroughRoute(t *testing.T) {
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	defer l.Close()
	asked := make(chan string, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b := make([]byte, 300)
		io.ReadFull(c, b[:3])
		c.Write([]byte{5, 0})
		io.ReadFull(c, b[:5])
		n := int(b[4])
		io.ReadFull(c, b[:n+2])
		asked <- string(b[:n])
		c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		c.Read(b)
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 3\r\nConnection: close\r\n\r\nvia")
	}()
	code, body := get(t, &Proxy{SOCKS: l.Addr().String(), Lookup: resolves("93.184.216.34")}, "http://example.test/")
	if code != 200 || body != "via" || <-asked != "example.test" {
		t.Fatalf("%d %q", code, body)
	}
}
