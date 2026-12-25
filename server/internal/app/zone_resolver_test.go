package app

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// Propagation is asked at the nameservers of the zone that holds the name, also when they are on a private network.
func TestAuthoritativeResolverAsksTheZonesNameservers(t *testing.T) {
	var asked []string
	r := authoritativeResolver{lookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
		asked = append(asked, name)
		if name == "example.test." {
			return []*net.NS{{Host: "127.0.0.1."}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := r.LookupTXT(ctx, "_acme-challenge.regions.example.test"); err == nil {
		t.Fatal("a nameserver that does not run answered")
	}
	if strings.Join(asked, ",") != "_acme-challenge.regions.example.test.,regions.example.test.,example.test." {
		t.Fatalf("walk %v", asked)
	}
}
