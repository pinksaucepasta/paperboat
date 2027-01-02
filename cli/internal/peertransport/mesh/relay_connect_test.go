package mesh

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// deadRelay is a relay region whose server accepts and drops every connection, counting the connects.
func deadRelay(t *testing.T, id tailcfg.DERPRegionID) (*tailcfg.DERPRegion, *atomic.Int64, net.Listener) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var connects atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connects.Add(1)
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	name := "dead" + string(rune('0'+id))
	return &tailcfg.DERPRegion{RegionID: id, RegionCode: name, Nodes: []*tailcfg.DERPNode{{Name: name, RegionID: id, HostName: "127.0.0.1", IPv4: "127.0.0.1", DERPPort: port, STUNPort: -1, InsecureForTests: true}}}, &connects, ln
}

// relayConnectsWhileAllDown dials peers handshakes at once for window while both relays of the engine are down and
// returns how many connects the relays saw.
func relayConnectsWhileAllDown(t *testing.T, peers int, window time.Duration) int64 {
	t.Helper()
	one, oneConnects, oneListener := deadRelay(t, 1)
	two, twoConnects, twoListener := deadRelay(t, 2)
	allowed := map[key.NodePublic]netip.Addr{}
	contacts := map[key.NodePublic]PeerContact{}
	for i := range peers {
		k := key.NewNode().Public()
		allowed[k] = netip.AddrFrom16([16]byte{0xfd, 0x7a, 0x11, 0x5c, 0xa1, 0xe0, 14: byte(i >> 8), 15: byte(i + 2)})
		contacts[k] = PeerContact{Disco: key.NewDisco().Public()}
	}
	s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::1"), AllowedPeers: allowed}
	if err := s.SetRelayRegions([]*tailcfg.DERPRegion{one, two}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closed := make(chan struct{})
		go func() { _ = s.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			// A receive blocked in a blockForeverConn that a rebind replaced without closing would block
			// WireGuard's BindClose (with TS_DEBUG_ALWAYS_USE_DERP).
			t.Error("the engine did not close within 10 s after its relays went away")
		}
	})
	if err := s.SetPeerContacts(contacts); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), window)
	defer cancel()
	var dials sync.WaitGroup
	for k, c := range contacts {
		dials.Go(func() {
			if conn, err := s.DialAuthorizedUDP(ctx, k, c.Disco, netip.AddrPortFrom(allowed[k], 443)); err == nil {
				_ = conn.Close()
				t.Error("a handshake succeeded with every relay down")
			}
		})
	}
	dials.Wait()
	connects := oneConnects.Load() + twoConnects.Load()
	_, _ = oneListener.Close(), twoListener.Close()
	return connects
}

// With the account's whole relay pair down, unanswered handshakes to many peers must not multiply relay connects:
// one connect per region is in flight at a time for all peers, a failed region is held for relayConnectHold, and
// each peer probes the other relays on a backoff. 24 peers cost about what one peer costs.
func TestRelayConnectsStayBoundedWithEveryRelayDown(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	const window = 7 * time.Second
	single := relayConnectsWhileAllDown(t, 1, window)
	many := relayConnectsWhileAllDown(t, 24, window)
	t.Logf("relay connects in %v with every relay down: 1 peer %d, 24 peers %d", window, single, many)
	// The limit is shared: without it many peers make several times one peer's connects. With it, the connects are
	// the engine's own home reconnects plus about one per region per hold, whatever the number of peers.
	if limit := 2 * single; many > limit {
		t.Fatalf("24 peers made %d relay connects, 1 peer %d: want at most %d", many, single, limit)
	}
}

// Only the first answer to our outstanding handshake moves the peer, and only one that echoes its nonce: a late answer
// to an earlier handshake, and a second answer from another relay do not.
func TestOnlyTheAnswerToOurHandshakeRecordsItsRegion(t *testing.T) {
	regions := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	one, two := regions.Regions[1], relayRegionCopy(regions.Regions[1], 2)
	peer := key.NewNode().Public()
	s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::50"),
		AllowedPeers: map[key.NodePublic]netip.Addr{peer: netip.MustParseAddr("fd7a:115c:a1e0::51")}}
	if err := s.SetRelayRegions([]*tailcfg.DERPRegion{one, two}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{peer: {Disco: key.NewDisco().Public()}}); err != nil {
		t.Fatal(err)
	}
	outstanding := func(nonce byte) *meowWait {
		w := &meowWait{ready: make(chan struct{}), nonce: [meowNonceLen]byte{nonce}}
		s.peerReadyMu.Lock()
		if s.peerReady == nil {
			s.peerReady = map[key.NodePublic]*meowWait{}
		}
		s.peerReady[peer] = w
		s.peerReadyMu.Unlock()
		return w
	}
	answered := func(w *meowWait) bool {
		select {
		case <-w.ready:
			return true
		default:
			return false
		}
	}
	answer := func(region tailcfg.DERPRegionID, pkt []byte) {
		answer, ok := parseMeowed(pkt)
		if !ok {
			t.Fatal("fixture: not an answer")
		}
		s.meowed(peer, region, answer)
	}
	if got := s.lb.peerDERPRegion(peer); got != one.RegionID {
		t.Fatalf("fixture: peer starts on %d, want %d", got, one.RegionID)
	}
	// A restart makes the engine ask once more in the background, under a probe of its own; the probes here are the test's.
	s.peerReadyMu.Lock()
	s.asking = map[key.NodePublic]bool{peer: true}
	s.peerReadyMu.Unlock()
	w := outstanding(7)
	answer(two.RegionID, meowed{nonce: [meowNonceLen]byte{6}, start: testStart}.encode()) // late answer to an earlier handshake
	if answered(w) || s.lb.peerDERPRegion(peer) != one.RegionID {
		t.Fatal("an answer to another handshake was taken")
	}
	answer(two.RegionID, meowed{nonce: w.nonce, start: testStart}.encode())
	if !answered(w) || s.lb.peerDERPRegion(peer) != two.RegionID {
		t.Fatalf("the answer to our handshake: answered %v, region %d", answered(w), s.lb.peerDERPRegion(peer))
	}
	answer(one.RegionID, meowed{nonce: w.nonce, start: testStart}.encode()) // the same answer again, from the peer's other relay
	if s.lb.peerDERPRegion(peer) != two.RegionID {
		t.Fatal("a second answer to an answered handshake moved the peer")
	}
	// Only the answer to the latest dial's own probe may report a restart: a late answer from the old process (or to
	// an earlier ping) carrying another start id never resets a fresh session.
	if got := s.peerStarts[peer]; got != testStart {
		t.Fatalf("the answer to our handshake recorded start %v", got)
	}
	other := [meowNonceLen]byte{42}
	w.probe = [meowNonceLen]byte{11}
	s.peerReady[peer] = w
	answer(one.RegionID, meowed{nonce: w.nonce, start: other}.encode())
	answer(one.RegionID, meowed{nonce: [meowNonceLen]byte{10}, start: other}.encode())
	if got := s.peerStarts[peer]; got != testStart {
		t.Fatalf("a stale answer recorded start %v", got)
	}
	answer(one.RegionID, meowed{nonce: w.probe, start: other}.encode())
	if got := s.peerStarts[peer]; got != other || w.probe != ([meowNonceLen]byte{}) {
		t.Fatalf("the probe's answer: start %v, probe %v", got, w.probe)
	}
	// A question was on its way when a stream to the noted process opened. Only the answer about that process moves it.
	openFlow(t, s, peer)
	w.probe = [meowNonceLen]byte{12}
	answer(one.RegionID, meowed{nonce: w.probe, start: testStart}.encode())
	if got := s.peerStarts[peer]; got != other || w.probe == ([meowNonceLen]byte{}) {
		t.Fatalf("an answer to a question from before the stream: start %v, probe %v", got, w.probe)
	}
	answer(one.RegionID, meowed{nonce: w.probe, start: testStart, keep: other}.encode())
	if got := s.peerStarts[peer]; got != testStart {
		t.Fatalf("the answer that the stream's process is dead: start %v", got)
	}
}

// An answer to our handshake racing a contact change (a peer that moved relay) must not deadlock: meowed must not
// hold peerReadyMu while setPeerRelayRegion takes policyMu, because SetPeerContacts and InvalidateAuthorizedPeer
// hold policyMu while they take peerReadyMu. The test forces that interleaving: it holds policyMu, lets the answer
// arrive, then invalidates the peer under policyMu, which must not wait on the answer.
func TestHandshakeAnswerRacingAContactChangeDoesNotDeadlock(t *testing.T) {
	regions := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	one, two := regions.Regions[1], relayRegionCopy(regions.Regions[1], 2)
	peer := key.NewNode().Public()
	s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::70"),
		AllowedPeers: map[key.NodePublic]netip.Addr{peer: netip.MustParseAddr("fd7a:115c:a1e0::71")}}
	if err := s.SetRelayRegions([]*tailcfg.DERPRegion{one, two}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{peer: {Disco: key.NewDisco().Public()}}); err != nil {
		t.Fatal(err)
	}
	w := &meowWait{ready: make(chan struct{}), nonce: [meowNonceLen]byte{5}}
	s.peerReadyMu.Lock()
	s.peerReady = map[key.NodePublic]*meowWait{peer: w}
	s.peerReadyMu.Unlock()

	s.lb.policyMu.Lock() // a contact change is under way
	answered := make(chan struct{})
	go func() { s.meowed(peer, two.RegionID, meowed{nonce: w.nonce, start: testStart}); close(answered) }()
	time.Sleep(100 * time.Millisecond) // the answer is now waiting for policyMu inside setPeerRelayRegion
	invalidated := make(chan struct{})
	go func() { s.invalidateAuthorizedPeerLocked(peer); close(invalidated) }()
	select {
	case <-invalidated:
	case <-time.After(3 * time.Second):
		s.lb.policyMu.Unlock() // unwind the deadlock so the test binary can finish
		<-invalidated
		t.Fatal("invalidating a peer under policyMu waited on a handshake answer: ABBA deadlock")
	}
	s.lb.policyMu.Unlock()
	select {
	case <-answered:
	case <-time.After(3 * time.Second):
		t.Fatal("the handshake answer did not finish after the contact change")
	}
	// The dial waiting on w is released: awaitMeow puts this claimed waiter back, later answers skip it, and its
	// dial re-checks admission itself.
	select {
	case <-w.ready:
	default:
		t.Fatal("an answer claimed while its waiter was invalidated never released the dial: it stalls to its deadline")
	}
}

// A failed nonce source fails the handshake before anything is sent, never sends a zero nonce, and leaves no
// waiter behind.
func TestHandshakeFailsWhenTheNonceSourceFails(t *testing.T) {
	regions := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	peer := key.NewNode().Public()
	s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::80"), Region: regions.Regions[1],
		AllowedPeers: map[key.NodePublic]netip.Addr{peer: netip.MustParseAddr("fd7a:115c:a1e0::81")}}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	failed := errors.New("entropy unavailable")
	old := meowNonceRead
	meowNonceRead = func([]byte) (int, error) { return 0, failed }
	t.Cleanup(func() { meowNonceRead = old })
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	if err := s.awaitMeow(ctx, peer, nil); !errors.Is(err, failed) {
		t.Fatalf("handshake with a failed nonce source: %v", err)
	}
	s.peerReadyMu.Lock()
	_, left := s.peerReady[peer]
	s.peerReadyMu.Unlock()
	if left {
		t.Fatal("a failed handshake left a waiter with a zero nonce")
	}
}

// A client that restarts with the same keys keeps its (derived) disco key, so its dead direct address stays
// trusted and our handshake response would go there alone. Only a changed start id drops the path, and the client
// stays admitted.
func TestRestartedClientsPathIsForgottenOnItsPing(t *testing.T) {
	regions := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	peer := key.NewNode().Public()
	s := &Server{Key: key.NewNode(), LocalAddr: netip.MustParseAddr("fd7a:115c:a1e0::50"),
		AllowedPeers: map[key.NodePublic]netip.Addr{peer: netip.MustParseAddr("fd7a:115c:a1e0::51")}}
	if err := s.SetRelayRegions([]*tailcfg.DERPRegion{regions.Regions[1]}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	disco := key.NewDisco().Public()
	if !s.lb.onMeow(peer, disco) {
		t.Fatal("fixture: peer not admitted")
	}
	first, second := [meowNonceLen]byte{1}, [meowNonceLen]byte{2}
	if restarted := s.recordPeerStart(peer, first); restarted {
		t.Fatal("the first start id reported a restart")
	}
	if restarted := s.recordPeerStart(peer, first); restarted {
		t.Fatal("a repeated start id reported a restart")
	}
	if restarted := s.recordPeerStart(peer, second); !restarted {
		t.Fatal("a changed start id did not report a restart")
	}
	s.lb.forgetPeerPath(peer)
	s.lb.mu.Lock()
	defer s.lb.mu.Unlock()
	if n := s.lb.clients[peer]; n == nil || n.DiscoKey != disco || s.lb.clientByAddr[n.Addresses[0].Addr()] != peer {
		t.Fatal("the restarted client is no longer admitted with its address")
	}
}
