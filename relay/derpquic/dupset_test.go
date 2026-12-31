package derpquic

import (
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/quicend"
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
		for range 2 { // slow to answer, but its connection is alive
			if err := a.SendControl(kb, question(1).data); err != nil {
				t.Fatal(err)
			}
			receive(t, first, ka, question(1).data)
			time.Sleep(silentWait + 50*time.Millisecond)
		}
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

// The connection of the worker that has the peer's session breaks beside a newer worker's (2026-12-25: after an access rule
// was saved, a computer's open streams all hung). The peer's next handshake waits for that worker instead of going to the
// other one, which would replace the session; back on a new connection, the worker has its peer again.
func TestAPeerWaitsForItsWorkersNextConnection(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	a, older, newer := f.client(address, ca, ga), f.client(address, cb, gb), f.client(address, cb, gb)
	initiation, response := append([]byte{1, 0, 0, 0}, make([]byte, 144)...), append([]byte{2, 0, 0, 0}, make([]byte, 88)...)
	claim := func(c *Client, start string) {
		t.Helper()
		if err := c.SendControl(kb, []byte("meow\x02"+strings.Repeat("\x00", 8)+strings.Repeat(start, 8))); err != nil {
			t.Fatal(err)
		}
	}
	send := func(from *Client, to key.NodePublic, packet []byte) {
		t.Helper()
		if err := from.Send(to, packet); err != nil {
			t.Fatal(err)
		}
	}
	started := func(n int) func() bool {
		return func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			known := 0
			for _, p := range s.registeredConnsLocked() {
				if p.start != [8]byte{} {
					known++
				}
			}
			return known == n
		}
	}
	connect(t, a)
	connect(t, older)
	claim(older, "o")
	send(older, ka, response)
	receive(t, a, kb, response)
	connect(t, newer)
	claim(newer, "n")
	eventually(t, started(2))

	older.mu.Lock()
	broken := older.current
	older.mu.Unlock()
	broken.conn.CloseWithError(9, "broken")
	eventually(t, started(1))
	send(a, kb, initiation)
	eventually(t, func() bool { return s.droppedBy[DroppedNotHolder].Load() == 1 })

	connect(t, older)
	claim(older, "o")
	eventually(t, started(2))
	send(a, kb, initiation)
	receive(t, older, ka, initiation)
}

// Only a registered connection gets a lost one's peers back, and only once: one the relay has already removed can still be
// read for a moment, and once the worker has left for good its peers' handshakes wait for nobody.
func TestALostConnectionsPeersGoToTheNextRegisteredOneOnce(t *testing.T) {
	k, peer, now := key.NewNode().Public(), key.NewNode().Public(), time.Now()
	initiation := packet{data: append([]byte{1, 0, 0, 0}, make([]byte, 144)...)}
	claims := packet{data: []byte("meow\x02" + strings.Repeat("\x00", 8) + strings.Repeat("o", 8)), control: true}
	s := bareServer()
	p := conns(s, k, 4)
	other, broken, removed, next := p[0], p[1], p[2], p[3]
	s.knowProcessLocked(broken, claims)
	s.takeLocked(broken, peer, peerSession{})
	s.unregisterLocked(removed)
	broken.ended.failure.Store(&quicend.Failure{Reason: "broken"})
	s.unregisterLocked(broken)

	s.knowProcessLocked(removed, claims)
	if len(removed.sessions) != 0 || !s.awaitsLocked(k, peer, initiation, now) {
		t.Fatal("a removed connection took the lost one's peers")
	}
	s.knowProcessLocked(next, claims)
	if s.holderLocked(other, peer) != next {
		t.Fatal("the worker's next connection did not get its peers back")
	}
	s.unregisterLocked(next)
	if s.awaitsLocked(k, peer, initiation, now) {
		t.Fatal("a handshake waits for a worker that has left")
	}
}

// The peer's handshakes stay with the worker of its session, one lost packet included, whichever worker is active. One
// left unanswered (a killed worker stays registered until its connection times out) goes round the others.
func TestAHandshakeLeftUnansweredGoesToTheNextWorker(t *testing.T) {
	k, peer, now := key.NewNode().Public(), key.NewNode().Public(), time.Now()
	initiation, response := packet{data: append([]byte{1, 0, 0, 0}, make([]byte, 144)...)}, packet{data: append([]byte{2, 0, 0, 0}, make([]byte, 88)...)}
	data, fake := packet{data: []byte{4, 0, 0, 0, 9}}, packet{data: initiation.data, control: true}
	s := bareServer()
	p := conns(s, k, 3) // the newest is the active one
	var refused *peerConn
	to := func(msg packet, after time.Duration, want *peerConn) {
		t.Helper()
		if got := s.memberForLocked(s.dups[k], k, peer, msg, now.Add(after), func(q *peerConn) bool { return q != refused }); got != want {
			t.Fatalf("after %s: worker %d, want %d", after, slices.Index(p, got), slices.Index(p, want))
		}
	}
	s.noteSentLocked(p[2], peer, fake)
	to(data, 0, p[2])
	s.noteSentLocked(p[1], peer, response)
	to(data, time.Second, p[1])
	to(initiation, 2*time.Second, p[1])
	to(initiation, 7*time.Second, p[1]) // the first was lost
	s.noteSentLocked(p[1], peer, response)
	to(initiation, 20*time.Second, p[1]) // answered: the wait starts anew
	to(fake, 29*time.Second, p[1])       // no handshake
	to(initiation, 29*time.Second, p[0])
	to(data, 30*time.Second, p[0])
	to(initiation, 38*time.Second, p[2])
	to(initiation, 47*time.Second, p[1])
	s.noteSentLocked(p[0], peer, initiation) // the holder owes an answer, but an older one trying to reach the peer gives none
	to(data, 48*time.Second, p[1])
	s.noteSentLocked(p[2], peer, initiation)
	to(data, 49*time.Second, p[2])
	to(data, time.Hour, p[2]) // on a direct path all that time, now back: still the worker with its session

	// A worker that does not admit the peer keeps it for a moment, then neither holds it nor takes its turn.
	s.noteSentLocked(p[2], peer, response)
	refused = p[2]
	to(data, 302*time.Second, p[1])       // the active one is refused: the newest that is not
	to(initiation, 303*time.Second, p[2]) // for a moment perhaps: the caller drops it, WireGuard repeats it
	refused = nil
	to(initiation, 308*time.Second, p[2])
	s.noteSentLocked(p[2], peer, response)
	refused = p[2]
	to(initiation, 430*time.Second, p[2])
	to(initiation, 435*time.Second, p[2])
	to(initiation, 440*time.Second, p[1]) // for good
	to(initiation, 449*time.Second, p[0])

	// Answered on a direct path, unseen here: the next handshake, two minutes later, is a new one.
	refused = nil
	s.noteSentLocked(p[1], peer, response)
	to(initiation, 1001*time.Second, p[1])
	to(initiation, 1121*time.Second, p[1])
}

func control(text string) packet { return packet{data: []byte(text), control: true} }

// question is what the CLI's process start asks before it dials (peertransport/mesh/disco.go EncodeMeowPing).
func question(start byte) packet {
	return control("meow\x01" + strings.Repeat("k", 72) + strings.Repeat(string(rune(start)), 8))
}

// On a direct route the relay sees only the question who is there: it goes to the worker that has the peer, and no other
// worker answers it or tells the peer its addresses. A dead one's connection stays registered for up to 45 s: silent, it
// does not keep the peer, whose repeats reach the newest worker within its dial.
func TestAPeersQuestionGoesToTheWorkerThatHasIt(t *testing.T) {
	k, peer, now := key.NewNode().Public(), key.NewNode().Public(), time.Now()
	answer, address, data := control("meow\x02"+strings.Repeat("n", 16)), control("TS\U0001f4ac call me maybe"), packet{data: make([]byte, 64)}
	data.data[0] = 4
	s := bareServer()
	p := conns(s, k, 3)
	to := func(msg packet, after time.Duration, want *peerConn) {
		t.Helper()
		if got := s.memberForLocked(s.dups[k], k, peer, msg, now.Add(after), func(*peerConn) bool { return true }); got != want {
			t.Fatalf("after %s: worker %d, want %d", after, slices.Index(p, got), slices.Index(p, want))
		}
	}
	stranger := func(from *peerConn, want bool) {
		t.Helper()
		if s.strangerLocked(from, peer, answer) != want || s.strangerLocked(from, peer, address) != want {
			t.Fatalf("worker %d may not answer: %v, want %v", slices.Index(p, from), !want, want)
		}
	}
	s.noteSendLocked(p[0])
	to(address, 0, p[2]) // nobody has it: the newest, though an older one sends
	to(data, 0, p[0])
	to(question(1), 0, p[2])
	s.noteSentLocked(p[0], peer, answer)
	to(address, 9*time.Second, p[0])
	to(question(1), 10*time.Second, p[0])
	stranger(p[0], false)
	stranger(p[2], true)
	to(question(1), 10*time.Second+100*time.Millisecond, p[0])
	to(question(1), 10*time.Second+700*time.Millisecond, p[0])
	to(question(1), 12*time.Second, p[2])
	to(question(1), 12*time.Second+200*time.Millisecond, p[1])
	stranger(p[2], false)
	to(data, 13*time.Second, p[0]) // nobody else answered yet
	s.noteSentLocked(p[0], peer, answer)
	stranger(p[2], true) // it was only slow
	to(question(1), 20*time.Second, p[0])
	to(question(1), 22*time.Second, p[2])
	if !s.strangerLocked(p[1], peer, control("meow\x02"+strings.Repeat("\x00", 8)+strings.Repeat("n", 8))) {
		t.Fatal("a worker may claim the peer without answering its question")
	}
	s.noteSentLocked(p[2], peer, answer)
	to(data, 23*time.Second, p[2])
	stranger(p[0], true)
	s.noteSentLocked(p[0], peer, data) // the worker the peer left goes on sending
	s.noteSentLocked(p[0], peer, packet{data: append([]byte{1, 0, 0, 0}, make([]byte, 144)...)})
	to(data, 24*time.Second, p[2])

	s.takeLocked(p[0], peer, peerSession{})
	to(question(1), 30*time.Second, p[0])
	to(question(1), 30*time.Second+700*time.Millisecond, p[0])
	to(question(1), 40*time.Second, p[0]) // the next dial, after one without an answer
	to(question(1), 40*time.Second+300*time.Millisecond, p[2])
	s.takeLocked(p[0], peer, peerSession{questioned: now})
	to(question(1), 50*time.Second, p[0]) // too long ago to count
	to(question(1), 50*time.Second+300*time.Millisecond, p[0])

	s.noteSentLocked(p[0], peer, wireGuardResponsePacket)
	to(question(2), 60*time.Second, p[2]) // the peer itself restarted: it has no session

	// The worker lost its relay connection and made a new one: its data shows whose the peer is.
	s.takeLocked(p[0], peer, peerSession{})
	again := &peerConn{key: k}
	s.registerLocked(k, again)
	s.noteSentLocked(again, peer, data)
	if got := s.memberForLocked(s.dups[k], k, peer, data, now, func(*peerConn) bool { return true }); got != again {
		t.Fatal("the worker's new connection did not get its peer")
	}
}

var wireGuardResponsePacket = packet{data: append([]byte{2, 0, 0, 0}, make([]byte, 88)...)}

// A machine changed networks: its old connection is dead but registered. The new one, as soon as it says whose it is, has all
// the peers of that process, asked for or not, and none of another worker's.
func TestAProcessTakesItsPeersToItsNewConnection(t *testing.T) {
	k, peer, idle, others, now := key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public(), time.Now()
	data := packet{data: append([]byte{4, 0, 0, 0}, make([]byte, 60)...)}
	claim := func(start string) packet {
		msg := control("meow\x02" + strings.Repeat("\x00", 8) + strings.Repeat(start, 8))
		msg.peer = k // to itself, as on every new connection
		return msg
	}
	s := bareServer()
	p := conns(s, k, 2)
	for i, start := range []string{"a", "b"} {
		s.route(p[i], claim(start))
	}
	s.noteSentLocked(p[0], peer, claim("a"))
	s.noteSentLocked(p[0], idle, claim("a"))
	s.noteSentLocked(p[1], others, claim("b"))
	again := &peerConn{key: k}
	s.registerLocked(k, again)
	if !s.strangerLocked(again, peer, claim("a")) {
		t.Fatal("a connection of an unknown process may answer for the holder")
	}
	s.route(again, claim("a"))
	if s.strangerLocked(again, peer, claim("a")) {
		t.Fatal("the process's new connection may not answer")
	}
	for from, want := range map[key.NodePublic]*peerConn{peer: again, idle: again, others: p[1]} {
		if got := s.memberForLocked(s.dups[k], k, from, data, now, func(*peerConn) bool { return true }); got != want {
			t.Fatal("a peer is not with the connection of its own worker")
		}
	}
}

// An older worker shows its grant again beside a newer one, a further part of it or a fresh one: refused, its connection
// and every stream on it ended. A revocation still ends it, and nobody gets in with its generation.
func TestAnOlderWorkerRenewsItsGrantUntilItIsRevoked(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	k, cert := key.NewNode().Public(), certificate(t)
	g := f.grant(k, cert, "b")
	g.Generation = 2
	old := f.client(address, cert, g)
	connect(t, old)
	g.Generation = 3
	next := f.client(address, cert, g)
	connect(t, next)
	s.mu.Lock()
	older := s.dups[k].members[0]
	part := older.grant
	s.mu.Unlock()
	part.signedHash[0] ^= 1
	if err := s.admit(older, part, time.Now()); err != nil {
		t.Fatalf("a further part of the older worker's grant: %v", err)
	}
	conflict := part
	conflict.QUICPublicKey += "x" // another authority of the same generation, not a further part
	if err := s.admit(older, conflict, time.Now()); !errors.Is(err, ErrAdmission) {
		t.Fatalf("a conflicting grant of the worker's own generation: %v", err)
	}
	below := part
	below.Generation = 1
	if err := s.admit(older, below, time.Now()); !errors.Is(err, ErrAdmission) {
		t.Fatalf("a grant below the worker's own: %v", err)
	}
	if err := s.admit(&peerConn{}, part, time.Now()); !errors.Is(err, ErrAdmission) {
		t.Fatalf("a new connection with the older generation: %v", err)
	}
	if err := s.Revoke("account", "b", 3); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return !alive(old) })
	if err := s.admit(older, part, time.Now()); !errors.Is(err, ErrAdmission) || !alive(next) {
		t.Fatalf("the revoked worker's grant: %v; the newer worker alive: %v", err, alive(next))
	}
	if err := s.Revoke("account", "b", 4); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return !alive(next) })
}

// A peer may send as soon as one worker of the key admits it: a new worker's grant arrives in parts, and until it is
// whole the older worker goes on serving.
func TestAPeerMaySendWhileOneWorkerAdmitsIt(t *testing.T) {
	keys, grants, _ := tenThousandMeshGrants()
	s, p, q := pairedConnections(keys, grants)
	newer := &peerConn{key: q.key, grant: q.grant}
	newer.grant.AccountID = "account_b" // refuses every peer
	newer.grant.signedHash[0] ^= 1
	if s.dups == nil {
		s.dups = make(map[key.NodePublic]*dupSet)
	}
	s.registerLocked(q.key, newer)
	now := time.Now()
	if s.authorizedLocked(p, newer, now) || !s.sendAuthorized(p, q.key, now) {
		t.Fatal("the older worker's peer was refused")
	}
	s.unregisterLocked(q)
	if s.sendAuthorized(p, q.key, now) {
		t.Fatal("a peer no worker admits may send")
	}
}

// Update after update with a terminal open: the worker that has it stays registered, whatever the cap ends.
func TestTheCapKeepsTheWorkerAPeerHasItsSessionWith(t *testing.T) {
	s, k, peer := bareServer(), key.NewNode().Public(), key.NewNode().Public()
	holder := conns(s, k, 1)[0]
	s.takeLocked(holder, peer, peerSession{})
	for range 2 * maxRouteConnections {
		next := &peerConn{key: k}
		if dropped := s.registerLocked(k, next); dropped == holder {
			t.Fatal("the worker with the session was dropped")
		}
		s.noteSendLocked(next)
	}
	if !s.registeredLocked(holder) || len(s.dups[k].members) != maxRouteConnections {
		t.Fatal("the worker with the session is gone, or the cap does not hold")
	}
	holder.sessions = nil
	if dropped := s.registerLocked(k, &peerConn{key: k}); dropped != holder {
		t.Fatal("without a session the oldest was not the one dropped")
	}
}

// A connection's notes are bounded.
func TestSessionNotesAreBounded(t *testing.T) {
	s, p := bareServer(), &peerConn{key: key.NewNode().Public()}
	for range maxPeerSessions + 10 {
		s.takeLocked(p, key.NewNode().Public(), peerSession{})
	}
	if len(p.sessions) != maxPeerSessions {
		t.Fatalf("%d notes", len(p.sessions))
	}
}

// The older worker's relay connection was made anew after a peer had moved to the newer worker: what it still sends the peer
// does not take it back, for it is the older process although its connection is the newest. A peer whose question the newer
// one only answered meanwhile has its session with the older one still, and that one's data shows it.
func TestAnOlderWorkersNewConnectionDoesNotTakeBackAPeerThatMoved(t *testing.T) {
	k, moved, stayed := key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public()
	data, initiation := packet{data: append([]byte{4, 0, 0, 0}, make([]byte, 60)...)}, packet{data: append([]byte{1, 0, 0, 0}, make([]byte, 144)...)}
	claim := func(start string) packet {
		return control("meow\x02" + strings.Repeat("\x00", 8) + strings.Repeat(start, 8))
	}
	s := bareServer()
	p := conns(s, k, 2)
	s.knowProcessLocked(p[0], claim("1"))
	s.knowProcessLocked(p[1], claim("2"))
	s.unregisterLocked(p[0])
	s.noteSentLocked(p[1], moved, wireGuardResponsePacket)
	s.noteSentLocked(p[1], stayed, control("meow\x02"+strings.Repeat("n", 8)+strings.Repeat("2", 8)))

	again := &peerConn{key: k}
	s.registerLocked(k, again)
	s.knowProcessLocked(again, claim("1"))
	for _, late := range []packet{data, initiation, wireGuardResponsePacket} {
		s.noteSentLocked(again, moved, late)
	}
	s.noteSentLocked(again, stayed, data)
	if s.holderLocked(again, moved) != p[1] {
		t.Fatal("a late packet of the older worker took the peer back")
	}
	if s.holderLocked(again, stayed) != again {
		t.Fatal("an answer alone took the peer from the worker that has its session")
	}

	s.noteSentLocked(p[1], stayed, initiation) // the newer worker dials it, on what is now the older connection
	if s.holderLocked(again, stayed) != p[1] {
		t.Fatal("the newer worker's handshake did not take the peer")
	}
}

// A new command in the moment before the older worker is back on the relay: its question waits a little for that worker, for
// the newer one's answer would take the computer's session, and every stream open on it. Then whoever is there answers.
func TestAQuestionWaitsForAWorkerThatLostItsConnection(t *testing.T) {
	k, peer, now := key.NewNode().Public(), key.NewNode().Public(), time.Now()
	lose := func() *Server {
		s := bareServer()
		p := conns(s, k, 2)
		s.knowProcessLocked(p[0], control("meow\x02"+strings.Repeat("\x00", 8)+strings.Repeat("1", 8)))
		s.takeLocked(p[0], peer, peerSession{peerStart: [8]byte(slices.Repeat([]byte{1}, 8))})
		p[0].ended.failure.Store(&quicend.Failure{Reason: "broken"})
		s.unregisterLocked(p[0])
		return s
	}
	s := lose()
	if !s.awaitsLocked(k, peer, question(1), now) || !s.awaitsLocked(k, peer, question(1), now.Add(time.Second)) {
		t.Fatal("the newer worker was asked while the older one was connecting again")
	}
	again := &peerConn{key: k}
	s.registerLocked(k, again)
	s.knowProcessLocked(again, control("meow\x02"+strings.Repeat("\x00", 8)+strings.Repeat("1", 8)))
	if s.awaitsLocked(k, peer, question(1), now.Add(time.Second)) || s.memberForLocked(s.dups[k], k, peer, question(1), now, func(*peerConn) bool { return true }) != again {
		t.Fatal("the worker that is back is not asked")
	}
	s = lose()
	if s.awaitsLocked(k, peer, question(2), now) {
		t.Fatal("a peer that restarted waits for a session it no longer has")
	}
	s = lose()
	initiation := packet{data: append([]byte{1, 0, 0, 0}, make([]byte, 144)...)}
	if s.awaitsLocked(k, peer, question(1), now.Add(questionWait+time.Second)) || s.awaitsLocked(k, peer, initiation, now.Add(questionWait+time.Second)) {
		t.Fatal("a worker that does not come back is waited for")
	}
}

// The order is the processes', whatever the connections' is: the old one's packets on the earlier connection count for nothing
// once the peer has moved, the new one's claim of a session on a direct route holds, and an engine the old process made anew is
// not a newer process.
func TestThePeerStaysWithTheNewerProcess(t *testing.T) {
	k, now := key.NewNode().Public(), time.Now()
	data := packet{data: append([]byte{4, 0, 0, 0}, make([]byte, 60)...)}
	message := func(nonce, process, engine string) packet {
		return control("meow\x02" + strings.Repeat(nonce, 8) + strings.Repeat(process, 4) + strings.Repeat(engine, 4))
	}
	for name, step := range map[string]struct{ takes, late packet }{
		"answered, the old one on its first connection": {message("n", "2", "a"), packet{}},
		"claimed, the old one on a new connection":      {message("\x00", "2", "a"), message("\x00", "1", "z")},
		"claimed, the old one with a new engine":        {message("\x00", "2", "a"), message("\x00", "1", "y")},
	} {
		s, peer := bareServer(), key.NewNode().Public()
		p := conns(s, k, 2)
		s.knowProcessLocked(p[0], message("\x00", "1", "z")) // a random half above the new one's
		s.knowProcessLocked(p[1], message("\x00", "2", "a"))
		s.noteSentLocked(p[1], peer, step.takes)
		old := p[0]
		if step.late.data != nil {
			old = &peerConn{key: k}
			s.registerLocked(k, old)
			s.knowProcessLocked(old, step.late)
		}
		s.noteSentLocked(old, peer, data)
		if got := s.memberForLocked(s.dups[k], k, peer, data, now, func(*peerConn) bool { return true }); got != p[1] {
			t.Errorf("%s: a late packet took the peer back", name)
		}
	}
}
