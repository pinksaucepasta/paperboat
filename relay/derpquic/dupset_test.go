package derpquic

import (
	"crypto/rand"
	"errors"
	"testing"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=keyed-peer-connection-registry
	"tailscale.com/types/key"
)

func alive(c *Client) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current != nil && c.current.conn.Context().Err() == nil
}

// L15: during an update a machine's old and new runtime worker register the same key with the relay. Before, the
// newer registration ended the older one (code 1), the older fetched a fresh grant and took the route back, and new
// connections timed out while the two fought (macOS device run: relay_admission_denied/restored, generation 18 -> 40).
// Now both stay (Tailscale's dupClientSet): packets for the key go to the newest registration, a member that sends
// becomes the active one (lastWriterIsActive), and when the active one leaves the other is promoted.
func TestTwoConnectionsOfOneKeyBothStayAndTheActiveOneGetsTraffic(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	a := f.client(address, ca, ga)
	connect(t, a)
	old := f.client(address, cb, gb)
	connect(t, old)
	gb.Generation = 2 // the next worker's grant: the endpoint's generation moved on
	next := f.client(address, cb, gb)
	connect(t, next)

	data := make([]byte, 200)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	data[0] = 4
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, next, ka, data) // the newest registration is active
	if !alive(old) {
		t.Fatal("the older registration of the key was ended")
	}

	reply := []byte("old worker's session")
	if err := old.SendControl(ka, reply); err != nil {
		t.Fatal(err)
	}
	receive(t, a, kb, reply)
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, old, ka, data) // the last writer is active

	if err := next.SendControl(ka, reply); err != nil {
		t.Fatal(err)
	}
	receive(t, a, kb, reply)
	next.Close()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.dups[routeKey(kb, [32]byte{})] == nil })
	if err := a.Send(kb, data); err != nil {
		t.Fatal(err)
	}
	receive(t, old, ka, data) // the active one left: the other is promoted
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.peers) != 2 {
		t.Fatalf("%d routes registered, want 2", len(s.peers))
	}
}

// The set of one key is bounded: past maxRouteConnections the oldest registration is ended.
func TestConnectionsOfOneKeyAreCapped(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	var clients []*Client
	for i := range maxRouteConnections + 1 {
		g.Generation = uint64(i + 1)
		c := f.client(address, cert, g)
		connect(t, c)
		clients = append(clients, c)
	}
	eventually(t, func() bool { return !alive(clients[0]) })
	for _, c := range clients[1:] {
		if !alive(c) {
			t.Fatal("a registration under the cap was ended")
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.dups[routeKey(k, [32]byte{})]; d == nil || len(d.members) != maxRouteConnections {
		t.Fatalf("set %+v, want %d members", d, maxRouteConnections)
	}
}

func bareServer() *Server {
	return &Server{peers: map[key.NodePublic]*peerConn{}, dups: map[key.NodePublic]*dupSet{}}
}

func conns(s *Server, k key.NodePublic, n int) []*peerConn {
	var ps []*peerConn
	for range n {
		p := &peerConn{key: k}
		if dropped := s.registerLocked(k, p); dropped != nil {
			panic("dropped under the cap")
		}
		ps = append(ps, p)
	}
	return ps
}

// Tailscale's promotion: the active one leaving hands the route to the most recent sender left, else the newest.
func TestTheActiveConnectionLeavingPromotesTheLastSenderElseTheNewest(t *testing.T) {
	k := key.NewNode().Public()
	s := bareServer()
	p := conns(s, k, 3)
	s.unregisterLocked(p[2])
	if s.peers[k] != p[1] {
		t.Fatal("no sender: the newest left was not promoted")
	}

	s = bareServer()
	p = conns(s, k, 3)
	s.noteSendLocked(p[0])
	s.noteSendLocked(p[1])
	s.noteSendLocked(p[0])
	s.noteSendLocked(p[2])
	s.unregisterLocked(p[2])
	if s.peers[k] != p[0] {
		t.Fatal("the most recent sender left was not promoted")
	}
	s.unregisterLocked(p[0])
	if s.peers[k] != p[1] || s.dups[k] != nil {
		t.Fatalf("active %p, set %+v; want the last member alone", s.peers[k], s.dups[k])
	}
	s.unregisterLocked(p[1])
	if len(s.peers) != 0 {
		t.Fatal("the route outlived its last connection")
	}
}

// A connection that sent before a second one registered (the old worker serving sessions) counts as a sender, and
// the cap ends members that never sent before any sender.
func TestTheCapKeepsTheConnectionsThatSent(t *testing.T) {
	k := key.NewNode().Public()
	s := bareServer()
	first := &peerConn{key: k}
	s.registerLocked(k, first)
	s.noteSendLocked(first)
	p := append([]*peerConn{first}, conns(s, k, maxRouteConnections-1)...)
	last := &peerConn{key: k}
	if dropped := s.registerLocked(k, last); dropped != p[1] {
		t.Fatalf("dropped %p, want the oldest that never sent (%p)", dropped, p[1])
	}
	s.unregisterLocked(last)
	if s.peers[k] != first {
		t.Fatal("the connection that sent before the others registered was not promoted")
	}
}

// A renewal of a member's grant keeps its place: it does not take the route from the active connection, and a
// connection already ended is not registered again.
func TestARenewalDoesNotMakeAMemberActive(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	connect(t, f.client(address, cert, g))
	g.Generation = 2
	connect(t, f.client(address, cert, g))
	s.mu.Lock()
	d := s.dups[k]
	if d == nil {
		s.mu.Unlock()
		t.Fatal("the key has one connection")
	}
	older, active := d.members[0], s.peers[k]
	renewed := older.grant
	s.mu.Unlock()
	renewed.Generation = 3
	if err := s.admit(older, renewed, time.Now()); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	moved := s.peers[k] != active || older.grant.Generation != 3
	s.unregisterLocked(older)
	s.mu.Unlock()
	if moved {
		t.Fatal("the renewal moved the route or did not take")
	}
	renewed.Generation = 4
	err := s.admit(older, renewed, time.Now())
	s.mu.Lock()
	defer s.mu.Unlock()
	if !errors.Is(err, ErrAdmission) || s.registeredLocked(older) {
		t.Fatalf("renewal of an ended connection: %v", err)
	}
}

// A revocation ends every connection of the endpoint, not only the active one.
func TestRevokeEndsEveryConnectionOfTheKey(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	old := f.client(address, cert, g)
	connect(t, old)
	g.Generation = 2
	next := f.client(address, cert, g)
	connect(t, next)
	if err := s.Revoke("account", "b", 3); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return !alive(old) && !alive(next) })
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.peers) != 0 || len(s.dups) != 0 {
		t.Fatalf("%d routes, %d sets left", len(s.peers), len(s.dups))
	}
}

// A revocation below a generation the fence already holds still ends the older worker's connection kept beside the
// newer one, and keeps the newer one.
func TestRevokeBelowTheFenceEndsTheOlderConnectionOfTheKey(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	old := f.client(address, cert, g)
	connect(t, old)
	g.Generation = 2
	next := f.client(address, cert, g)
	connect(t, next)
	if err := s.Revoke("account", "b", 2); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return !alive(old) })
	if !alive(next) {
		t.Fatal("the connection of the generation still valid was ended")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dups[k] != nil || s.peers[k] == nil || s.peers[k].grant.Generation != 2 {
		t.Fatal("the older connection is still registered")
	}
}

// A peer relay asking for a key's grant gets the freshest one among the key's connections: tokens first, then the
// highest generation, then the latest expiry, not merely the active connection's.
func TestMeshAnswersWithTheFreshestGrantOfTheKey(t *testing.T) {
	k := key.NewNode().Public()
	s := bareServer()
	p := conns(s, k, 3) // p[2] is active
	p[2].tokens, p[2].tokenGeneration, p[2].grant.ExpiresAt = []string{"t2"}, 2, 100
	p[0].tokens, p[0].tokenGeneration, p[0].grant.ExpiresAt = []string{"t0"}, 2, 200
	if got := s.freshestGrantLocked(k); got != p[0] {
		t.Fatal("the active connection's grant won over a later-expiring one of its generation")
	}
	p[1].tokens, p[1].tokenGeneration, p[1].grant.ExpiresAt = []string{"t1"}, 3, 50
	if got := s.freshestGrantLocked(k); got != p[1] {
		t.Fatal("not the connection of the highest generation")
	}
}

// Only an authorized send makes a member active: a packet the relay drops does not take the key's route.
func TestADroppedSendDoesNotMakeAMemberActive(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k := key.NewNode().Public()
	cert := certificate(t)
	g := f.grant(k, cert, "b")
	old := f.client(address, cert, g)
	connect(t, old)
	g.Generation = 2
	connect(t, f.client(address, cert, g))
	s.mu.Lock()
	active := s.peers[k]
	s.mu.Unlock()
	if err := old.Send(key.NewNode().Public(), []byte("not paired")); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return s.Snapshot().Dropped > 0 })
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.peers[k] != active {
		t.Fatal("a dropped send from the older connection took the route")
	}
}

// Updates in a row: the peer's WireGuard session stays with the worker that has its keys, however many newer ones register
// and send, and its next handshake goes there too. Before, a new worker's registration took the packets, and a handshake
// that reached it replaced the session, which ended the streams the older worker still served.
func TestAPeerKeepsTheWorkerItHasItsSessionWith(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	a := f.client(address, ca, ga)
	connect(t, a)
	first := f.client(address, cb, gb)
	connect(t, first)
	initiation, response, data := append([]byte{1, 0, 0, 0}, make([]byte, 144)...), append([]byte{2, 0, 0, 0}, make([]byte, 88)...), append([]byte{4, 0, 0, 0}, make([]byte, 60)...)
	send := func(from *Client, to key.NodePublic, packet []byte) {
		t.Helper()
		if err := from.Send(to, packet); err != nil {
			t.Fatal(err)
		}
	}
	send(a, kb, initiation)
	receive(t, first, ka, initiation)
	send(first, ka, response)
	receive(t, a, kb, response)

	var newer *Client
	for generation := uint64(2); generation <= 3; generation++ { // two updates
		gb.Generation = generation
		newer = f.client(address, cb, gb)
		connect(t, newer)
		send(a, kb, data)
		receive(t, first, ka, data)
		if err := newer.SendControl(ka, []byte("the new worker sends")); err != nil {
			t.Fatal(err)
		}
		receive(t, a, kb, []byte("the new worker sends"))
		send(a, kb, data)
		receive(t, first, ka, data)
		send(a, kb, initiation) // the session's two minutes are over
		receive(t, first, ka, initiation)
		send(first, ka, response)
		receive(t, a, kb, response)
	}

	first.Close()
	eventually(t, func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		d := s.dups[routeKey(kb, [32]byte{})]
		return d != nil && len(d.members) == 2
	})
	send(a, kb, initiation)
	receive(t, newer, ka, initiation)
}

// A killed worker stays registered until its connection times out: the peer's next handshake after holderSilent without a
// sign of it goes to the new worker, while a live one that lost the first keeps the peer.
func TestASilentWorkerLosesThePeer(t *testing.T) {
	k, peer, now := key.NewNode().Public(), key.NewNode().Public(), time.Now()
	initiation, data := []byte{1, 0, 0, 0, 9}, []byte{4, 0, 0, 0, 9}
	for _, alive := range []bool{false, true} {
		s := bareServer()
		p := conns(s, k, 2)
		s.noteSendLocked(p[0]) // the old worker is the active one too
		p[0].noteSessionLocked(peer, initiation, now)
		pick := func(packet []byte, after time.Duration) *peerConn {
			return s.sessionHolderLocked(k, peer, packet, now.Add(after))
		}
		if pick(data, 0) != p[0] || pick(initiation, 0) != p[0] || pick(initiation, holderSilent-1) != p[0] {
			t.Fatal("the session's worker lost the peer at once")
		}
		if alive {
			p[0].ended.bytesIn.Add(1)
		}
		want := p[1]
		if alive {
			want = p[0]
		}
		if pick(initiation, holderSilent) != want {
			t.Fatalf("alive %v: the handshake went to the wrong worker", alive)
		}
	}
	s := bareServer()
	p := conns(s, k, 2)
	p[0].noteSessionLocked(peer, initiation, now)
	if s.sessionHolderLocked(k, peer, data, now.Add(sessionLife)) != p[1] {
		t.Fatal("a session that ended still holds the peer")
	}
}
