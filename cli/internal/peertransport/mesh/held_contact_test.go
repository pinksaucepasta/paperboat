package mesh

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/filter"
)

// During an update the contact names the new worker's addresses while the old worker serves its open streams. The open flow
// went to the new worker, which has no keys for it. It stays with the old one now, also through a dial that nobody answers: this
// computer's own network may be gone. A dial after the old one is gone and its flow closed uses the new addresses, with no
// relay to say that the machine answers as another process.
func TestAnOpenFlowKeepsItsWorkerWhileANewOneStarts(t *testing.T) {
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::74"), netip.MustParseAddr("fd7a:115c:a1e0::75")
	start := func(name string, k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		s := &Server{Key: k, LocalAddr: addr, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr},
			ServedUDPPorts: []filter.PortRange{{First: 443, Last: 443}}, OnUDP: func(uint16) func(ConnPacketConn) {
				return func(c ConnPacketConn) {
					defer c.Close()
					var buffer [64]byte
					for {
						if _, err := c.Read(buffer[:]); err != nil {
							return
						}
						if _, err := c.Write([]byte(name)); err != nil {
							return
						}
					}
				}
			}}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	contact := func(to, from *Server) {
		t.Helper()
		c := PeerContact{Disco: from.lb.discoPublic(), Endpoints: restartPeerEndpoints(t, from)}
		if err := to.SetPeerContacts(map[key.NodePublic]PeerContact{from.Key.Public(): c}); err != nil {
			t.Fatal(err)
		}
	}
	dial := func(from, host *Server) ConnPacketConn {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		c, err := from.DialAuthorizedUDP(ctx, hostKey.Public(), host.lb.discoPublic(), netip.AddrPortFrom(hostAddr, 443))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	answeredBy := func(c ConnPacketConn, want string, limit time.Duration) {
		t.Helper()
		var buffer [64]byte
		for deadline := time.Now().Add(limit); ; {
			_ = c.SetDeadline(time.Now().Add(time.Second))
			if _, err := c.Write([]byte("who")); err == nil {
				if n, err := c.Read(buffer[:]); err == nil {
					if got := string(buffer[:n]); got != want {
						t.Fatalf("%q answered, want %q", got, want)
					}
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q did not answer within %s", want, limit)
			}
		}
	}

	client := start("client", clientKey, clientAddr, hostKey.Public(), hostAddr)
	installed := func() []netip.AddrPort {
		client.lb.mu.Lock()
		defer client.lb.mu.Unlock()
		return client.lb.contacts[hostKey.Public()].Endpoints
	}
	old := start("old", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(client, old)
	contact(old, client)
	client.lb.peerAnsweredAs(hostKey.Public(), old.startID) // as over a relay
	flow := dial(client, old)
	answeredBy(flow, "old", 12*time.Second)

	next := start("next", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(next, client)
	contact(client, next)
	for range 8 { // past the 6.5 s a direct path is trusted for without an answer
		answeredBy(flow, "old", 2*time.Second)
		time.Sleep(time.Second)
	}

	oldAt := installed()
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(SessionHeld)
	unanswered, cancel := context.WithTimeout(t.Context(), heldContactWait+2*time.Second)
	defer cancel()
	if c, err := client.DialAuthorizedUDP(unanswered, hostKey.Public(), next.lb.discoPublic(), netip.AddrPortFrom(hostAddr, 443)); err == nil {
		_ = c.Close()
		t.Fatal("a dial left the addresses of an open flow")
	}
	if at := installed(); !slices.Equal(at, oldAt) {
		t.Fatalf("an unanswered dial moved an open flow from %v to %v", oldAt, at)
	}
	if err := flow.Close(); err != nil {
		t.Fatal(err)
	}
	answeredBy(dial(client, next), "next", 12*time.Second)
}

// New addresses wait only while the process that has the installed ones is the one that answers.
func TestNewAddressesWaitForAnotherProcess(t *testing.T) {
	peer := key.NewNode().Public()
	at := func(ports ...uint16) (eps []netip.AddrPort) {
		for _, port := range ports {
			eps = append(eps, netip.AddrPortFrom(netip.MustParseAddr("192.0.2.30"), port))
		}
		return eps
	}
	b := &locoBackend{contacts: map[key.NodePublic]PeerContact{peer: {Endpoints: at(1)}}}
	change := func(next, want []netip.AddrPort) {
		t.Helper()
		got := b.holdEndpointsLocked(peer, b.contacts[peer].Endpoints, next)
		b.contacts[peer] = PeerContact{Endpoints: got}
		if !slices.Equal(got, want) {
			t.Fatalf("installed %v, want %v", got, want)
		}
	}
	first, second, third := [meowNonceLen]byte{1}, [meowNonceLen]byte{2}, [meowNonceLen]byte{3}
	change(at(2), at(2)) // it never answered: nothing to lose
	b.peerAnsweredAs(peer, first)
	change(at(2, 3), at(2, 3)) // the same port: the same process
	change(at(4), at(2, 3))
	change(at(5), at(2, 3)) // a second update
	b.peerAnsweredAs(peer, first)
	if got := b.contacts[peer].Endpoints; !slices.Equal(got, at(2, 3)) {
		t.Fatalf("the same process answered and %v was installed", got)
	}
	b.peerAnsweredAs(peer, second)
	if got := b.contacts[peer].Endpoints; !slices.Equal(got, at(5)) {
		t.Fatalf("another process answered: installed %v", got)
	}
	change(at(6), at(5)) // its own addresses are installed: an update right after waits again
	change(at(5), at(5))
	b.peerAnsweredAs(peer, third) // restarted, its addresses still unknown
	change(at(5), at(5))
	change(at(7), at(7))
	change(at(8), at(7))
	b.installHeld(peer) // a dial stayed without an answer
	if got := b.contacts[peer].Endpoints; !slices.Equal(got, at(8)) {
		t.Fatalf("after an unanswered dial: %v", got)
	}
}

// The relay orders a machine's two processes by the first half of their start ids (relay/derpquic/dupset.go leftLocked): an
// engine the old process made anew after the new one started is still the old process's.
func TestAStartIDNamesItsProcess(t *testing.T) {
	older, newer, rebuilt := newStartID(255), newStartID(256), newStartID(255)
	if slices.Compare(older[:4], newer[:4]) >= 0 || !slices.Equal(older[:4], rebuilt[:4]) || older == rebuilt {
		t.Fatalf("start ids %x, then %x, and %x rebuilt", older, newer, rebuilt)
	}
}

// Both workers of a machine run, and this computer's last stream to the old one has ended: its next dial goes to the new one, on
// a direct path too, where the old one would go on answering. Before, it stayed with the old one until that exited.
func TestADialAfterTheLastFlowLeavesTheOldWorker(t *testing.T) {
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::7a"), netip.MustParseAddr("fd7a:115c:a1e0::7b")
	host := hostKey.Public()
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		s := &Server{Key: k, LocalAddr: addr, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr}}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	client := start(clientKey, clientAddr, host, hostAddr)
	disco := discoPrivateForNode(hostKey).Public()
	at := func(port uint16) []netip.AddrPort {
		return []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("192.0.2.30"), port)}
	}
	contact := func(endpoints []netip.AddrPort) {
		t.Helper()
		if err := client.SetPeerContacts(map[key.NodePublic]PeerContact{host: {Disco: disco, Endpoints: endpoints}}); err != nil {
			t.Fatal(err)
		}
	}
	old := [meowNonceLen]byte{1}
	contact(at(1))
	client.recordPeerStart(host, old)
	client.lb.peerAnsweredAs(host, old)
	leaves := func(what string, want bool, endpoints []netip.AddrPort) {
		t.Helper()
		before := client.askingStart(host)
		client.leaveOldProcess(host)
		client.lb.mu.Lock()
		got := client.lb.contacts[host].Endpoints
		client.lb.mu.Unlock()
		if left := client.askingStart(host) != before; left != want || !slices.Equal(got, endpoints) {
			t.Fatalf("%s: left the old worker %v, want %v; the machine is at %v, want %v", what, left, want, got, endpoints)
		}
	}
	leaves("one worker", false, at(1))

	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	flow := client.trackFlow(host, conn)
	flow.note(nil)
	contact(at(2))
	leaves("a stream is open", false, at(1))
	if err := flow.Close(); err != nil {
		t.Fatal(err)
	}
	leaves("the last stream has ended", true, at(2))
	leaves("asked again", false, at(2))
	if start := client.askingStart(key.NewNode().Public()); start != client.startID {
		t.Fatal("another machine is asked with another start id")
	}
}
