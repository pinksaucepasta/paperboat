//go:build linux

package appcore

import (
	"context"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// TestDNSLocalTTLsAreShort: a machine renamed or replaced by a workspace switch must reach browsers within seconds,
// so positive answers carry 5 s and negative ones an SOA bounding their cache to 10 s (RFC 2308).
func TestDNSLocalTTLsAreShort(t *testing.T) {
	d := &resolverDNS{core: testCore(t), lastRefresh: time.Now()} // no refresh: no session in tests
	ctx := context.Background()

	var msg dnsmessage.Message
	if err := msg.Unpack(d.answer(ctx, query(t, "homelab.example.test.", dnsmessage.TypeA), "udp")); err != nil {
		t.Fatal(err)
	}
	if len(msg.Answers) != 1 || msg.Answers[0].Header.TTL != 5 || len(msg.Authorities) != 0 {
		t.Fatalf("A answer = %+v, authorities %+v; want one answer with TTL 5 and no SOA", msg.Answers, msg.Authorities)
	}

	for _, tc := range []struct {
		name string
		kind dnsmessage.Type
		code dnsmessage.RCode
	}{
		{"nobody.example.test.", dnsmessage.TypeA, dnsmessage.RCodeNameError},
		{"homelab.example.test.", dnsmessage.TypeAAAA, dnsmessage.RCodeSuccess}, // no data
	} {
		var neg dnsmessage.Message
		if err := neg.Unpack(d.answer(ctx, query(t, tc.name, tc.kind), "udp")); err != nil {
			t.Fatal(err)
		}
		if neg.RCode != tc.code || len(neg.Answers) != 0 || len(neg.Authorities) != 1 {
			t.Fatalf("%s %v: rcode %v answers %d authorities %d", tc.name, tc.kind, neg.RCode, len(neg.Answers), len(neg.Authorities))
		}
		soa, ok := neg.Authorities[0].Body.(*dnsmessage.SOAResource)
		h := neg.Authorities[0].Header
		if !ok || h.Type != dnsmessage.TypeSOA || h.Name.String() != "example.test." || h.TTL != 10 || soa.MinTTL != 10 {
			t.Fatalf("%s %v: authority %+v %+v; want example.test. SOA with TTL and minimum 10", tc.name, tc.kind, h, neg.Authorities[0].Body)
		}
	}
}
