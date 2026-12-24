package main

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
)

// An empty zone is fine, the server fills it; a name that leads elsewhere is named with where it leads.
func TestTheNamesOfTheServerAreFreeOrLeadHere(t *testing.T) {
	zone := map[string][]dnsrecords.Record{}
	n := &serverNames{company: "Company", hosts: []string{"api.pb.example.test", "app.pb.example.test"}, address: netip.MustParseAddr("192.168.1.7"),
		list: func(_ context.Context, name string) ([]dnsrecords.Record, error) { return zone[name], nil }}
	zone["api.pb.example.test"] = []dnsrecords.Record{{Name: "api.pb.example.test", Type: "TXT", Value: "a note"}}
	if missing, err := n.missing(t.Context()); err != nil || !slices.Equal(missing, n.hosts) {
		t.Fatalf("an empty zone: %q %v", missing, err)
	}
	zone["api.pb.example.test"] = []dnsrecords.Record{{Name: "api.pb.example.test", Type: "A", Value: "192.168.1.7"}}
	if missing, err := n.missing(t.Context()); err != nil || !slices.Equal(missing, n.hosts[1:]) {
		t.Fatalf("one record is there: %q %v", missing, err)
	}
	for _, r := range []dnsrecords.Record{{Type: "A", Value: "203.0.113.9"}, {Type: "AAAA", Value: "2001:db8::1"}, {Type: "CNAME", Value: "other.example.test"}} {
		zone["app.pb.example.test"] = []dnsrecords.Record{r}
		if _, err := n.missing(t.Context()); err == nil || !strings.Contains(err.Error(), "app.pb.example.test already points to "+r.Value) {
			t.Errorf("%s: %v", r.Type, err)
		}
	}
	if n, err := openServerNames(t.Context(), nil, "pb.example.test", "box.example.test", nil); n != nil || err != nil {
		t.Errorf("a machine known by a name: %v %v", n, err)
	}
}
