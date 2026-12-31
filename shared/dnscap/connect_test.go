package dnscap

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// dnsStub is a DNS server on loopback that answers every A query with 192.0.2.10, or, silent, never answers.
func dnsStub(t *testing.T, silent bool) string {
	t.Helper()
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	go func() {
		buffer := make([]byte, 512)
		for {
			n, from, err := server.ReadFrom(buffer)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if silent || query.Unpack(buffer[:n]) != nil || len(query.Questions) != 1 {
				continue
			}
			query.Header.Response, query.Header.RecursionAvailable, query.Additionals = true, true, nil
			if question := query.Questions[0]; question.Type == dnsmessage.TypeA {
				query.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class, TTL: 60}, Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 10}}}}
			}
			if reply, err := query.Pack(); err == nil {
				_, _ = server.WriteTo(reply, from)
			}
		}
	}()
	return server.LocalAddr().String()
}

// deadFirst makes lookup a Go resolver whose first server never answers. The resolver passes each configured server in
// turn to Dial; here the first dial of all reaches the silent one and every later one the working one.
func deadFirst(t *testing.T) (silent string) {
	t.Helper()
	wait, old, servers := dnsServerWait, lookup, systemServers
	dnsServerWait = 1100 * time.Millisecond
	forget := func() { // another test's silent servers are on loopback too
		mutedMu.Lock()
		defer mutedMu.Unlock()
		clear(muted)
	}
	forget()
	t.Cleanup(func() {
		dnsServerWait, lookup, systemServers = wait, old, servers
		forget()
	})
	silent = dnsStub(t, true)
	working := dnsStub(t, false)
	systemServers = func() []string { return []string{silent, working} }
	var dials atomic.Int32
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return dialServer(ctx, "udp", silent)
		}
		return dialServer(ctx, "udp", working)
	}}
	lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return resolver.LookupNetIP(ctx, "ip4", host+".")
	}
	return silent
}

func reaches(want string) func(context.Context, string) error {
	return func(_ context.Context, address string) error {
		if address != want {
			return errors.New("dialed " + address)
		}
		return nil
	}
}

// Behind a dead first DNS server a probe still succeeds, its time is the connect only, the server is named, and once
// the name has verified, no probe waits for DNS again.
func TestConnectTimeBehindADeadFirstNameserver(t *testing.T) {
	deadFirst(t)
	const address = "relay-dead-first.example.test:443"
	took, err := ConnectTime(t.Context(), address, 500*time.Millisecond, reaches("192.0.2.10:443"))
	if err != nil || took > 500*time.Millisecond {
		t.Fatalf("connect time %s, %v", took, err)
	}
	if got := SilentServers(); !slices.Equal(got, []string{"127.0.0.1"}) {
		t.Fatalf("silent servers = %v", got)
	}
	Verified("relay-dead-first.example.test", &net.TCPAddr{IP: net.ParseIP("192.0.2.10"), Port: 443})
	lookup = func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("looked up again") }
	started := time.Now()
	if _, err := ConnectTime(t.Context(), address, 500*time.Millisecond, reaches("192.0.2.10:443")); err != nil || time.Since(started) > 100*time.Millisecond {
		t.Fatalf("the second probe took %s: %v", time.Since(started), err)
	}
}

// A kept address that no longer connects is looked up again; a name that never resolved and does not now fails.
func TestConnectTimeWhenLookupsOrTheKeptAddressFail(t *testing.T) {
	old := lookup
	t.Cleanup(func() { lookup = old })
	Verified("moved.example.test", &net.TCPAddr{IP: net.ParseIP("192.0.2.20"), Port: 443})
	lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("192.0.2.21")}, nil
	}
	if _, err := ConnectTime(t.Context(), "moved.example.test:443", time.Second, reaches("192.0.2.21:443")); err != nil {
		t.Fatal(err)
	}
	lookup = func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("all servers dead") }
	if _, err := ConnectTime(t.Context(), "moved.example.test:443", time.Second, reaches("192.0.2.20:443")); err != nil {
		t.Fatalf("a failing lookup lost the kept address: %v", err)
	}
	if _, err := ConnectTime(t.Context(), "never.example.test:443", time.Second, reaches("192.0.2.20:443")); err == nil {
		t.Fatal("a name that never resolved connected")
	}
}
