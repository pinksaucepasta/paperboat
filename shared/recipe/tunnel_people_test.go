package recipe

import (
	"slices"
	"strings"
	"testing"
)

// A list of people makes the tunnel private; it and a chosen address name are for web tunnels only.
func TestTunnelPeopleAndSubdomain(t *testing.T) {
	r, err := Parse("ci.jsonc", []byte(`{"tunnels": [{"target": "3000", "allow": ["Ana@Example.test", "*@example.test"], "subdomain": "my-shop", "domain": "App.Example.test. "}]}`))
	if err != nil {
		t.Fatal(err)
	}
	tunnel := r.Tunnels[0]
	if tunnel.Access != "private" || !slices.Equal(tunnel.Allow, []string{"ana@example.test", "*@example.test"}) || tunnel.Subdomain != "my-shop" || tunnel.Domain != "app.example.test" {
		t.Fatalf("tunnel %+v", tunnel)
	}
	for doc, want := range map[string]string{
		`{"tunnels": [{"target": "3000", "access": "public", "allow": ["a@example.test"]}]}`:                              `allow names the people of a private tunnel`,
		`{"tunnels": [{"target": "3000", "access": "team", "allow": ["a@example.test"]}]}`:                                `allow names the people of a private tunnel`,
		`{"tunnels": [{"target": "tcp://localhost:22", "allow": ["a@example.test"]}]}`:                                    `only a web app has a list of people`,
		`{"tunnels": [{"target": "udp://localhost:53", "subdomain": "my-dns"}]}`:                                          `only a web app has a subdomain`,
		`{"tunnels": [{"target": "udp://localhost:53", "access": "private"}]}`:                                            `a UDP tunnel is public`,
		`{"tunnels": [{"target": "udp://localhost:53", "access": "team"}]}`:                                               `a UDP tunnel is public`,
		`{"tunnels": [{"target": "udp://localhost:53", "allow": ["a@example.test"]}]}`:                                    `a UDP tunnel is public`,
		`{"tunnels": [{"target": "tcp://localhost:22", "access": "team"}]}`:                                               `only a web app can be for the team`,
		`{"tunnels": [{"target": "tcp://localhost:22", "domain": "db.example.test"}]}`:                                    `only a web app has its own domain`,
		`{"tunnels": [{"target": "3000", "domain": "https://app.example.test"}]}`:                                         `domain is a full host name`,
		`{"tunnels": [{"target": "3000", "host_header": "localhost:3000"}]}`:                                              `without a port`,
		`{"tunnels": [{"target": "3000", "allow": ["a@example.test"]}, {"target": "3000", "allow": ["b@example.test"]}]}`: `in the list twice`,
		`{"tunnels": [{"target": "3000", "allow": ["not an address"]}]}`:                                                  `allow is a list of email addresses`,
	} {
		if _, err := Parse("ci.jsonc", []byte(doc)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", doc, err)
		}
	}
	// Another list is the same tunnel; anything else is another one.
	other := tunnel
	other.Allow = []string{"ben@example.test"}
	if other.Key() != tunnel.Key() || len(tunnel.Allow) != 2 {
		t.Fatal("a changed list made another tunnel")
	}
	other.Subdomain = "shop-2"
	if other.Key() == tunnel.Key() {
		t.Fatal("a changed address name is the same tunnel")
	}
}
