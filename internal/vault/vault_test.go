package vault

import (
	"context"
	"testing"
)

func TestLogin(t *testing.T) {
	item := `{"id":"i1","collectionIds":["agents"],"login":{"username":"u","password":"p","uris":[{"uri":"https://Example.com/login"},{"uri":"app.example.org"}]}}`
	b := &Bitwarden{CollectionID: "agents", Run: func(context.Context, ...string) ([]byte, error) { return []byte(item), nil }}
	l, err := b.Login(context.Background(), "i1")
	if err != nil || l.Password != "p" || len(l.Domains) != 2 || l.Domains[0] != "example.com" {
		t.Fatalf("%v %v", l.Domains, err)
	}
	b.CollectionID = "other"
	if _, err := b.Login(context.Background(), "i1"); err == nil {
		t.Fatal("an item outside the collection was read")
	}
	if _, err := b.Login(context.Background(), "--session"); err == nil {
		t.Fatal("a flag was taken as an id")
	}
}
