package testfixtures

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/shared/dnsrecords"
)

type fakeDNS struct {
	records map[string]dnsrecords.Record // by owner and id
	created []string                     // owners
}

func (f *fakeDNS) Create(_ context.Context, owner string, r dnsrecords.Record) (string, error) {
	id := strings.Repeat("a", 31) + string(rune('0'+len(f.records)))
	f.records[owner+id] = r
	f.created = append(f.created, owner)
	return id, nil
}
func (f *fakeDNS) Made(_ context.Context, owner, id string) (dnsrecords.Record, bool, error) {
	r, ok := f.records[owner+id]
	return r, ok, nil
}
func (f *fakeDNS) Delete(_ context.Context, owner, id string) error {
	delete(f.records, owner+id)
	return nil
}

func newService(dns DNS) *Service {
	return &Service{cfg: Config{Audit: audit.NewWriter(nil), Token: strings.Repeat("t", 32), Domain: "smoke.example.test", DNS: dns}}
}

func TestCreateRecordIsConfinedToTheTestDomain(t *testing.T) {
	dns := &fakeDNS{records: map[string]dnsrecords.Record{}}
	s := newService(dns)
	for _, bad := range []struct{ typ, name, content string }{
		{"CNAME", "smoke.example.test", "edge.example.test"}, // the domain itself
		{"CNAME", "x.example.test", "edge.example.test"},     // sibling
		{"CNAME", "x.smoke.example.test.evil.test", "e.example.test"},
		{"CNAME", "*.smoke.example.test", "edge.example.test"}, // wildcard
		{"CNAME", "-x.smoke.example.test", "edge.example.test"},
		{"CNAME", "x..smoke.example.test", "edge.example.test"},
		{"MX", "x.smoke.example.test", "edge.example.test"}, // type
		{"CNAME", "x.smoke.example.test", "10.0.0.1"},       // CNAME to an address
		{"A", "x.smoke.example.test", "10.0.0.1"},           // private address
		{"A", "x.smoke.example.test", "::1"},
		{"TXT", "x.smoke.example.test", ""},
		{"TXT", "x.smoke.example.test", strings.Repeat("v", 256)},
	} {
		if _, err := s.CreateRecord(t.Context(), bad.typ, bad.name, bad.content); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: err = %v, want ErrInvalid", bad, err)
		}
	}
	if len(dns.created) != 0 {
		t.Fatalf("refused requests reached the provider: %+v", dns.created)
	}
	for _, good := range []struct{ typ, name, content string }{
		{"CNAME", "Smoke-Domain-1.Smoke.Example.Test.", "edge.example.test."},
		{"TXT", "_challenge.a.smoke.example.test", "v=token 123"},
		{"A", "x.smoke.example.test", "203.0.113.9"},
	} {
		r, err := s.CreateRecord(t.Context(), good.typ, good.name, good.content)
		if err != nil || r.ID == "" || r.Name != strings.ToLower(strings.TrimSuffix(good.name, ".")) {
			t.Errorf("%+v: %+v %v", good, r, err)
		}
	}
	if got := dns.created[0]; got != Owner {
		t.Fatalf("record not marked as a fixture: %+v", got)
	}
}

func TestGetAndDeleteOnlyTouchTheServicesOwnRecords(t *testing.T) {
	dns := &fakeDNS{records: map[string]dnsrecords.Record{
		"someone_else" + strings.Repeat("b", 32): {Type: "CNAME", Name: "x.smoke.example.test", Value: "e.example.test"},
		Owner + strings.Repeat("c", 32):          {Type: "CNAME", Name: "api.example.test", Value: "e.example.test"},
	}}
	s := newService(dns)
	mine, err := s.CreateRecord(t.Context(), "CNAME", "x.smoke.example.test", "edge.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Record(t.Context(), mine.ID); err != nil || got.Name != "x.smoke.example.test" {
		t.Fatalf("own record: %+v %v", got, err)
	}
	for _, foreign := range []string{strings.Repeat("b", 32), strings.Repeat("c", 32), strings.Repeat("d", 32)} {
		if err := s.DeleteRecord(t.Context(), foreign); !errors.Is(err, ErrRecordNotFound) {
			t.Errorf("delete %s: %v, want ErrRecordNotFound", foreign[:4], err)
		}
	}
	if len(dns.records) != 3 {
		t.Errorf("a record that is not the fixtures' own was deleted: %v", dns.records)
	}
	for _, id := range []string{"x", "../zones", strings.Repeat("A", 32)} {
		if err := s.DeleteRecord(t.Context(), id); !errors.Is(err, ErrInvalid) {
			t.Errorf("id %q: %v, want ErrInvalid", id, err)
		}
	}
	if err := s.DeleteRecord(t.Context(), mine.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(t.Context(), mine.ID); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("deleted record still found: %v", err)
	}
}

func TestUnconfiguredDNSRefuses(t *testing.T) {
	s := &Service{cfg: Config{Audit: audit.NewWriter(nil), Token: strings.Repeat("t", 32)}}
	if _, err := s.Zone(); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
	if _, err := s.CreateRecord(t.Context(), "TXT", "x.smoke.example.test", "v"); !errors.Is(err, ErrNotConfigured) {
		t.Fatal(err)
	}
}

func TestAuthenticateIsExactAndTheLimiterBounds(t *testing.T) {
	s, err := New(Config{Audit: audit.NewWriter(nil), Token: strings.Repeat("t", 32)})
	if err != nil {
		t.Fatal(err)
	}
	if !s.Authenticate(strings.Repeat("t", 32)) || s.Authenticate("") || s.Authenticate(strings.Repeat("t", 31)) || s.Authenticate(strings.Repeat("u", 32)) {
		t.Fatal("authentication is not exact")
	}
	denied := 0
	for range 100 {
		if ok, _ := s.Allow(); !ok {
			denied++
		}
	}
	if denied < 50 {
		t.Fatalf("rate limit let %d of 100 immediate calls through", 100-denied)
	}
	if _, err := New(Config{Audit: audit.NewWriter(nil), Token: "short"}); err == nil {
		t.Fatal("a short token was accepted")
	}
}
