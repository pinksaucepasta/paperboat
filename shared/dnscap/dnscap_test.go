package dnscap

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// slowServer is a DNS server on loopback that answers each A query after wait with address, or that the name does not exist.
func slowServer(t *testing.T, wait time.Duration, address string) string {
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
			if query.Unpack(buffer[:n]) != nil || len(query.Questions) != 1 {
				continue
			}
			query.Header.Response, query.Header.RecursionAvailable, query.Additionals = true, true, nil
			if address == "" {
				query.Header.RCode = dnsmessage.RCodeNameError
			} else {
				question := query.Questions[0]
				query.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: question.Name, Class: question.Class, TTL: 60}, Body: &dnsmessage.AResource{A: netip.MustParseAddr(address).As4()}}}
			}
			if reply, err := query.Pack(); err == nil {
				time.AfterFunc(wait, func() { _, _ = server.WriteTo(reply, from) })
			}
		}
	}()
	return server.LocalAddr().String()
}

// ask looks a name up with a resolver whose system has these servers and is given the first one.
func ask(t *testing.T, servers ...string) (string, time.Duration) {
	t.Helper()
	old := systemServers
	t.Cleanup(func() { systemServers = old })
	systemServers = func() []string { return servers }
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return dialServer(ctx, "udp", servers[0])
	}}
	started := time.Now()
	addresses, err := resolver.LookupNetIP(t.Context(), "ip4", "host.example.test.")
	if err != nil {
		return err.Error(), time.Since(started)
	}
	return addresses[0].Unmap().String(), time.Since(started)
}

func TestServersAreRaced(t *testing.T) {
	const own, other = "192.0.2.1", "192.0.2.2"
	silent := dnsStub(t, true)
	t.Run("nobody answers", func(t *testing.T) {
		conn, err := dialServer(t.Context(), "udp", dnsStub(t, true))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second)) // the resolver's
		if _, err := conn.Write([]byte("query")); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if _, err = conn.Read(make([]byte, 512)); err == nil || time.Since(started) > dnsServerWait+time.Second {
			t.Fatal(err, time.Since(started))
		}
	})
	t.Run("a server that lost one packet still knows its own names", func(t *testing.T) {
		internal := slowServer(t, raceAfter/3, own)
		setMuted(internal, true)
		if got, _ := ask(t, internal, slowServer(t, 0, "")); got != own {
			t.Fatal(got)
		}
	})
	t.Run("another server answers for a dead one", func(t *testing.T) {
		if got, took := ask(t, silent, slowServer(t, 0, other)); got != other || took > 2*time.Second {
			t.Fatal(got, took)
		}
		if !slices.Contains(SilentServers(), "127.0.0.1") {
			t.Fatal("the dead server is not named")
		}
		if got, took := ask(t, silent, slowServer(t, 0, other)); got != other || took > raceAfter/2 {
			t.Fatal("the next lookup waited for it again:", got, took)
		}
	})
	t.Run("the system's order holds", func(t *testing.T) {
		if got, _ := ask(t, slowServer(t, raceAfter/3, own), slowServer(t, 0, other)); got != own {
			t.Fatal(got)
		}
	})
	t.Run("another server does not know the name", func(t *testing.T) {
		if got, _ := ask(t, slowServer(t, 2*time.Second, own), slowServer(t, 0, "")); got != own {
			t.Fatal(got)
		}
	})
}

// The connection is a packet connection: the resolver frames anything else as DNS over TCP.
func TestADeadNameserverIsGivenUpAtTheDeadline(t *testing.T) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	conn, err := New().Dial(context.Background(), "udp", silent.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, ok := conn.(net.PacketConn); !ok {
		t.Fatalf("%T is not a packet connection", conn)
	}
	start := time.Now()
	const wait = 1500 * time.Millisecond
	_ = conn.SetDeadline(start.Add(wait))
	if _, err := conn.Write([]byte("query")); err != nil {
		t.Fatal(err)
	}
	_, err = conn.Read(make([]byte, 512))
	if waited := time.Since(start); err == nil || waited < wait-200*time.Millisecond || waited > wait+time.Second {
		t.Fatalf("read ended after %s with %v, want a timeout after %s", waited.Round(time.Millisecond), err, wait)
	}
}
