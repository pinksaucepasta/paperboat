package app

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/publicdial"
)

// Propagation is checked at the closest enclosing zone's nameservers: a challenge name below the zone apex walks
// up to the zone that has NS records.
func TestAuthoritativeResolverFindsTheEnclosingZoneNameservers(t *testing.T) {
	asked := []string{}
	r := authoritativeResolver{lookupNS: func(_ context.Context, name string) ([]*net.NS, error) {
		asked = append(asked, name)
		if name == "example.test" {
			return []*net.NS{{Host: "ns1.example.test."}, {Host: "ns2.example.test."}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}}
	servers, err := r.nameservers(context.Background(), "_acme-challenge.regions.example.test")
	if err != nil || strings.Join(servers, ",") != "ns1.example.test,ns2.example.test" {
		t.Fatalf("servers %v %v", servers, err)
	}
	if strings.Join(asked, ",") != "_acme-challenge.regions.example.test,regions.example.test,example.test" {
		t.Fatalf("walk %v", asked)
	}
	if _, err := r.nameservers(context.Background(), "nothing.invalid"); err == nil {
		t.Fatal("a name with no enclosing zone returned nameservers")
	}
}

// Whoever owns a custom domain chooses its nameservers, so one on a private address is not asked.
func TestAuthoritativeResolverAsksOnlyPublicNameservers(t *testing.T) {
	r := authoritativeResolver{lookupNS: func(context.Context, string) ([]*net.NS, error) {
		return []*net.NS{{Host: "127.0.0.1."}}, nil
	}}
	if _, err := r.LookupTXT(t.Context(), "_acme-challenge.example.test"); err == nil || !strings.Contains(err.Error(), publicdial.ErrPrivateAddress.Error()) {
		t.Fatalf("a nameserver on this server's network was asked: %v", err)
	}
}
