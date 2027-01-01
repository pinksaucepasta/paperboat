package selfhost

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miekg/dns"
)

// A server set up under part of a domain (boat.example.com) finds the nameservers one level up; when nobody answers, the
// refusal is about names, and one pbh tries again.
func TestZoneServersOfPartOfADomain(t *testing.T) {
	lookup := func(_ context.Context, name string) ([]*net.NS, error) {
		if name == "example.test." {
			return []*net.NS{{Host: "ns1.dns.test."}, {Host: "ns2.dns.test."}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	servers, err := zoneServers(t.Context(), lookup, "boat.example.test")
	if err != nil || strings.Join(servers, " ") != "ns1.dns.test:53 ns2.dns.test:53" {
		t.Fatalf("servers = %v, %v", servers, err)
	}
	_, err = zoneServers(t.Context(), lookup, "nobodys.test")
	var refused *JoinError
	if !errors.As(joinFailure(err, "192.0.2.7:7277"), &refused) || refused.Code != "join_unreachable" || !strings.Contains(refused.Message, "nameservers of nobodys.test") {
		t.Fatalf("no nameservers = %v", err)
	}
}

// A nameserver that answers the node's A only from its third query on: the claim waits for it; one that never does
// times the claim out with the address it answered.
func TestServedByWaitsForEveryNameserver(t *testing.T) {
	var queries atomic.Int32
	exchange := func(_ context.Context, server string, m *dns.Msg) (*dns.Msg, error) {
		r := new(dns.Msg)
		r.SetReply(m)
		q := m.Question[0]
		if m.RecursionDesired {
			t.Errorf("authoritative queries must not ask for recursion")
		}
		late := server == "ns2:53" && queries.Add(1) < 3
		if q.Qtype == dns.TypeA && !late {
			r.Answer = append(r.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60}, A: net.ParseIP("192.0.2.7")})
		}
		return r, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := servedBy(ctx, []string{"ns1:53", "ns2:53"}, "europe-x-1.example.test", []string{"192.0.2.7"}, exchange); err != nil {
		t.Fatal(err)
	}
	if queries.Load() < 3 {
		t.Fatalf("returned before the late nameserver served the record (%d queries)", queries.Load())
	}

	ctx, cancel = context.WithTimeout(context.Background(), 1200*time.Millisecond)
	defer cancel()
	err := servedBy(ctx, []string{"ns1:53"}, "europe-x-1.example.test", []string{"192.0.2.8"}, exchange)
	if err == nil || !strings.Contains(err.Error(), "192.0.2.7") {
		t.Fatalf("a wrong address must time out naming what was answered, got %v", err)
	}
}

// An IPv6 node waits for its AAAA too; a stale AAAA where none is wanted is not served.
func TestServedByComparesAAAA(t *testing.T) {
	aaaa := "2001:db8::7"
	exchange := func(_ context.Context, _ string, m *dns.Msg) (*dns.Msg, error) {
		r := new(dns.Msg)
		r.SetReply(m)
		q := m.Question[0]
		if q.Qtype == dns.TypeA {
			r.Answer = append(r.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET}, A: net.ParseIP("192.0.2.7")})
		} else {
			r.Answer = append(r.Answer, &dns.AAAA{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeAAAA, Class: dns.ClassINET}, AAAA: net.ParseIP(aaaa)})
		}
		return r, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := servedBy(ctx, []string{"ns1:53"}, "n.example.test", []string{"192.0.2.7", aaaa}, exchange); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if err := servedBy(ctx, []string{"ns1:53"}, "n.example.test", []string{"192.0.2.7"}, exchange); err == nil {
		t.Fatal("an AAAA the node no longer has must not count as served")
	}
}

// A nameserver that fails (an error or SERVFAIL) never counts as serving, and the wait ends with ErrIngress.
func TestServedByTreatsFailuresAsNotServed(t *testing.T) {
	for _, fail := range []func(*dns.Msg) (*dns.Msg, error){
		func(*dns.Msg) (*dns.Msg, error) { return nil, errors.New("timeout") },
		func(m *dns.Msg) (*dns.Msg, error) {
			r := new(dns.Msg)
			r.SetRcode(m, dns.RcodeServerFailure)
			return r, nil
		},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
		err := servedBy(ctx, []string{"ns1:53"}, "n.example.test", nil, func(_ context.Context, _ string, m *dns.Msg) (*dns.Msg, error) { return fail(m) })
		cancel()
		if !errors.Is(err, ErrIngress) {
			t.Fatalf("a failing nameserver must not count as serving, got %v", err)
		}
	}
}
