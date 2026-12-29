package profile

import "testing"

func TestCheck(t *testing.T) {
	routes := map[string]string{"mac": "ts-mac:1055"}
	ok := Profile{ID: "shop", Name: "Shop", Level: SignedIn, Route: "mac", Domains: []string{"example.com"}}
	if err := ok.Check(routes); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Profile){
		"signed in without domains": func(p *Profile) { p.Domains = nil },
		"wildcard domain":           func(p *Profile) { p.Domains = []string{"*"} },
		"url as domain":             func(p *Profile) { p.Domains = []string{"https://example.com"} },
		"unknown route":             func(p *Profile) { p.Route = "us" },
		"accounts in a sandbox":     func(p *Profile) { p.Level = Sandbox; p.Accounts = []Account{{ID: "a", Item: "x"}} },
		"path as id":                func(p *Profile) { p.ID = "../x" },
	} {
		p := ok
		change(&p)
		if p.Check(routes) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Put(Profile{ID: "a", Name: "A", Level: Sandbox}); err != nil {
		t.Fatal(err)
	}
	again, err := Open(dir)
	if err != nil || len(again.All()) != 1 {
		t.Fatalf("not saved: %v", err)
	}
	if err := again.Delete("a"); err != nil || len(again.All()) != 0 {
		t.Fatalf("not deleted: %v", err)
	}
}
