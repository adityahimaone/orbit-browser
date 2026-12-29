package fill

import "testing"

func TestMatches(t *testing.T) {
	r := Request{Domains: []string{"example.com"}, Insecure: []string{"site.test:8080"}}
	for page, want := range map[string]bool{
		"https://example.com/login":          true,
		"https://auth.example.com/":          true,
		"http://example.com/login":           false,
		"https://example.com.evil.test/":     false,
		"https://evilexample.com/":           false,
		"https://example.com@evil.test/":     false,
		"https://evil.test/?u=example.com":   false,
		"data:text/html,https://example.com": false,
	} {
		if got := Matches(page, r); got != want {
			t.Errorf("%s: %v", page, got)
		}
	}
}
