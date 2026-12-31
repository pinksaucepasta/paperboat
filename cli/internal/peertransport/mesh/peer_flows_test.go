package mesh

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/tstest/integration"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/logger"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/filter"
)

// Two workers of one machine live, as during an update. While the older one's relay connection is being replaced, the relay
// gives a new dial's question to the newer one, and its answer took the WireGuard session and the addresses away from the
// older one: every stream open on it hung for good. The open flow stays with its worker now, and so does the new dial. Once
// the older worker is gone, the same answer moves the machine at once.
func TestAnotherWorkersAnswerDoesNotTakeASessionInUse(t *testing.T) {
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::76"), netip.MustParseAddr("fd7a:115c:a1e0::77")
	host := hostKey.Public()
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
	client := start("client", clientKey, clientAddr, host, hostAddr)
	disco := discoPrivateForNode(hostKey).Public()
	// dial opens a flow whose question to the machine is answered by the worker with this start id, as the relay chose it.
	dial := func(start [meowNonceLen]byte) ConnPacketConn {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		client.peerReadyMu.Lock()
		var before [2][meowNonceLen]byte
		if w := client.peerReady[host]; w != nil {
			before = [2][meowNonceLen]byte{w.nonce, w.probe}
		}
		client.peerReadyMu.Unlock()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			for ctx.Err() == nil {
				client.peerReadyMu.Lock()
				var asked [meowNonceLen]byte
				if w := client.peerReady[host]; w != nil && w.probe != before[1] {
					asked = w.probe
				} else if w != nil && w.nonce != before[0] {
					asked = w.nonce
				}
				client.peerReadyMu.Unlock()
				if asked != [meowNonceLen]byte{} {
					client.meowed(host, 1, asked, start)
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		c, err := client.DialAuthorizedUDP(ctx, host, disco, netip.AddrPortFrom(hostAddr, 443))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		<-answered
		return c
	}
	answeredBy := func(c ConnPacketConn, want string, limit time.Duration) {
		t.Helper()
		var buffer [64]byte
		for deadline := time.Now().Add(limit); ; {
			_ = c.SetDeadline(time.Now().Add(200 * time.Millisecond))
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

	old := start("old", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(client, old)
	contact(old, client)
	flow := dial(old.startID)
	answeredBy(flow, "old", 12*time.Second)

	next := start("next", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(next, client)
	contact(client, next)
	for range 3 { // the first question is a whole handshake or a probe, the later ones probes
		opened := dial(next.startID)
		answeredBy(flow, "old", 2*time.Second)
		answeredBy(opened, "old", 2*time.Second)
	}
	for range 8 { // past the 6.5 s a direct path is trusted for without an answer
		answeredBy(flow, "old", 2*time.Second)
		time.Sleep(time.Second)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(SessionHeld)
	answeredBy(dial(next.startID), "next", 3*time.Second)
}

// The other worker asks too, when its machine dials this one. Its question was noted as a restart: the addresses held back
// were installed, and the worker that has the session counted as the other one from then on. Over a real relay: while a flow
// is in use the question is answered and changes nothing, after that it moves the machine.
func TestAnotherWorkersQuestionDoesNotTakeASessionInUse(t *testing.T) {
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::78"), netip.MustParseAddr("fd7a:115c:a1e0::79")
	host, old := hostKey.Public(), [meowNonceLen]byte{1}
	client := startEchoEngine(t, region, clientKey, clientAddr, host, hostAddr, logger.Discard)
	next := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, logger.Discard)
	oldAt := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.30:1")}
	nextAt := []netip.AddrPort{netip.MustParseAddrPort("192.0.2.30:2")}
	contact := func(at []netip.AddrPort) {
		t.Helper()
		if err := client.SetPeerContacts(map[key.NodePublic]PeerContact{host: {Disco: next.lb.discoPublic(), Endpoints: at}}); err != nil {
			t.Fatal(err)
		}
	}
	contact(oldAt)
	client.recordPeerStart(host, old)
	client.lb.peerAnsweredAs(host, old)
	contact(nextAt) // held back: the old worker answers

	// ask sends the new worker's question and returns once the client answered it.
	ask := func() {
		t.Helper()
		next.peerReadyMu.Lock()
		delete(next.peerReady, clientKey.Public())
		next.peerReadyMu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), SessionHeld-time.Second)
		defer cancel()
		if err := next.prepareAuthorizedPeer(ctx, clientKey.Public(), client.lb.discoPublic()); err != nil {
			t.Fatalf("the question got no answer: %v", err)
		}
	}
	knows := func(start [meowNonceLen]byte, at []netip.AddrPort) {
		t.Helper()
		client.peerReadyMu.Lock()
		gotStart := client.peerStarts[host]
		client.peerReadyMu.Unlock()
		client.lb.mu.Lock()
		gotAt := client.lb.contacts[host].Endpoints
		client.lb.mu.Unlock()
		if gotStart != start || !slices.Equal(gotAt, at) {
			t.Fatalf("the client has process %x at %v, want %x at %v", gotStart, gotAt, start, at)
		}
	}

	conn, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.MustParseAddrPort("127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	flow := client.trackFlow(host, conn)
	flow.note(nil) // it received something just now
	ask()
	knows(old, oldAt)

	if err := flow.Close(); err != nil {
		t.Fatal(err)
	}
	ask()
	knows(next.startID, nextAt)
}

// The relay restarted, or this computer's network was gone: for longer than SessionHeld nothing was heard, and the newer worker
// is back on the relay first. The older one, with the open flow, gets its time from this computer's own new connection on.
func TestAnOpenFlowIsWaitedForAfterTheRelayConnectionIsMadeAnew(t *testing.T) {
	peer, silent := key.NewNode().Public(), time.Now().Add(-2*SessionHeld)
	s := &Server{flows: map[key.NodePublic]*peerFlows{peer: {open: 1, heard: silent}}}
	if s.inUse(peer) {
		t.Fatal("a silent flow holds the session")
	}
	s.relayConnected = time.Now()
	if !s.inUse(peer) {
		t.Fatal("the flow got no time on the new connection")
	}
	if s.forgetHeard(peer); s.inUse(peer) {
		t.Fatal("a peer that said it is leaving is waited for")
	}
	s.flows[peer].heard, s.relayConnected = silent, silent
	if s.inUse(peer) {
		t.Fatal("the flow holds the session for good")
	}
}

// Another relay than the machine's home may have a connection of the newer worker alone, so its answer there says nothing about
// the older one, which an open flow last heard some seconds ago: it does not take the session, and the home is asked again. The
// same answer over the home counts, and over any relay once the flow has been silent for long.
func TestAnAnswerOverAnotherRelayThanTheHomeDoesNotTakeAnOpenFlow(t *testing.T) {
	const home, other = tailcfg.DERPRegionID(1), tailcfg.DERPRegionID(2)
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	peer, old, next := key.NewNode().Public(), [meowNonceLen]byte{1}, [meowNonceLen]byte{2}
	for _, step := range []struct {
		name  string
		over  tailcfg.DERPRegionID
		heard time.Duration
		moves bool
	}{
		{"another relay", other, 2 * SessionHeld, false},
		{"the home", home, 2 * SessionHeld, true},
		{"another relay, long silent", other, 2 * sessionHeldElsewhere, true},
	} {
		s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::7c"), AllowedPeers: map[key.NodePublic]netip.Addr{peer: netip.MustParseAddr("fd7a:115c:a1e0::7d")}}
		if err := s.SetRelayRegions([]*tailcfg.DERPRegion{region, relayRegionCopy(region, other)}); err != nil {
			t.Fatal(err)
		}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{peer: {Disco: key.NewDisco().Public(), Home: home}}); err != nil {
			t.Fatal(err)
		}
		s.recordPeerStart(peer, old)
		s.flowsMu.Lock()
		s.flows = map[key.NodePublic]*peerFlows{peer: {open: 1, heard: time.Now().Add(-step.heard)}}
		s.flowsMu.Unlock()
		if err := s.lb.setPeerRelayRegion(peer, other); err != nil {
			t.Fatal(err)
		}
		w := &meowWait{ready: make(chan struct{}), nonce: [meowNonceLen]byte{9}}
		s.peerReadyMu.Lock()
		s.peerReady = map[key.NodePublic]*meowWait{peer: w}
		s.peerReadyMu.Unlock()
		s.meowed(peer, step.over, w.nonce, next)
		s.peerReadyMu.Lock()
		moved, answered := s.peerStarts[peer] == next, w.claimed
		s.peerReadyMu.Unlock()
		if moved != step.moves || answered != step.moves {
			t.Errorf("%s: the session moved %v, the question is answered %v, want %v", step.name, moved, answered, step.moves)
		}
		if !step.moves && s.lb.peerDERPRegion(peer) != home {
			t.Errorf("%s: the machine is not asked at its home again", step.name)
		}
	}
}
