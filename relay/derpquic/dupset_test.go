package derpquic

import (
	"errors"
	"fmt"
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

// A renewal of a member's grant keeps its place: it does not become the newest, and a
// connection already ended is not registered again.
func TestARenewalKeepsTheConnectionsPlace(t *testing.T) {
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
	if s.authorizedLocked(p, newer, now) || !s.sendAuthorized(p, q.key, NewestProcess, now) {
		t.Fatal("the older worker's peer was refused")
	}
	s.unregisterLocked(q)
	if s.sendAuthorized(p, q.key, NewestProcess, now) {
		t.Fatal("a peer no worker admits may send")
	}
}

// process is the start of an engine of process number n.
func process(n, start byte) Process { return Process{0, 0, 0, n, start} }

// is makes c a connection of this process, before it connects.
func is(c *Client, p Process) *Client { c.config.Process = p; return c }

// sender is a client whose packets go to the process in the variable to.
func sender(c *Client, to *Process, gone chan Process) *Client {
	c.config.PeerProcess = func(key.NodePublic, []byte) Process { return *to }
	c.config.Gone = func(_ key.NodePublic, p Process) { gone <- p }
	return c
}

// Two updates in a row, three processes of one key: each packet reaches the process it names, whichever connected or sent last,
// and one that names none the newest. The number says which is newest: an engine that an old process makes anew, or its new
// connection, is not. Before, the relay learned from the packets it saw which process a peer belonged to.
func TestAPacketReachesTheProcessItNames(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	ca, cb := certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	var to Process
	a := sender(f.client(address, ca, ga), &to, make(chan Process, 16))
	connect(t, a)
	first, second, third := process(1, 1), process(2, 1), process(3, 1)
	processes := map[Process]*Client{}
	for _, p := range []Process{first, second, third} {
		processes[p] = is(f.client(address, cb, gb), p)
		connect(t, processes[p])
	}
	n := 0
	reaches := func(what string, name Process, want *Client) {
		t.Helper()
		to, n = name, n+1
		data := []byte(fmt.Sprintf("%s %d", what, n))
		if err := a.Send(kb, data); err != nil {
			t.Fatal(err)
		}
		receive(t, want, ka, data)
		if err := a.SendControl(kb, data); err != nil {
			t.Fatal(err)
		}
		receive(t, want, ka, data)
	}
	for _, p := range []Process{first, second, third, first} {
		if err := processes[p].SendControl(ka, []byte("sends last")); err != nil {
			t.Fatal(err)
		}
		receive(t, a, kb, []byte("sends last"))
		reaches("the oldest", first, processes[first])
		reaches("the middle one", second, processes[second])
		reaches("the newest", third, processes[third])
		reaches("no name", NewestProcess, processes[third])
	}
	to = AllProcesses
	if err := a.SendControl(kb, []byte("everybody")); err != nil {
		t.Fatal(err)
	}
	for _, c := range processes {
		receive(t, c, ka, []byte("everybody"))
	}

	again := is(f.client(address, cb, gb), first) // a new connection of the oldest process, its old one not ended yet
	connect(t, again)
	reaches("the oldest, connected again", first, again)
	reaches("no name after that", NewestProcess, processes[third])
	_ = processes[first].Close()
	rebuilt := is(f.client(address, cb, gb), process(1, 2))
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.membersLocked(kb)) == 3 })
	connect(t, rebuilt)
	reaches("the oldest process's new engine", process(1, 2), rebuilt)
	reaches("no name after a rebuild", NewestProcess, processes[third])
	previous := is(f.client(address, cb, gb), process(4, 1)) // back to the previous pb: an older build, a later process
	connect(t, previous)
	reaches("no name after going back to the previous pb", NewestProcess, previous)
}

// A sender hears at once that the process it names has gone while another one of the peer is there, over both carriers, and nothing
// reaches the other one. A name is no right: it finds nobody outside the key. A peer that is gone altogether is no news.
func TestASenderHearsThatAProcessIsGone(t *testing.T) {
	f := newFixture(t)
	s, address, _ := f.start("127.0.0.1:0")
	ka, kb, kc := key.NewNode().Public(), key.NewNode().Public(), key.NewNode().Public()
	ca, cb, cc := certificate(t), certificate(t), certificate(t)
	ga, gb := f.grant(ka, ca, "a"), f.grant(kb, cb, "b")
	pairScopes(&ga, &gb)
	to, gone := process(1, 1), make(chan Process, 16)
	a := sender(f.client(address, ca, ga), &to, gone)
	connect(t, a)
	old, next := is(f.client(address, cb, gb), process(1, 1)), is(f.client(address, cb, gb), process(2, 1))
	connect(t, old)
	connect(t, next)
	stranger := is(f.client(address, cc, f.grant(kc, cc, "c")), process(9, 9))
	connect(t, stranger)
	if err := a.Send(kb, []byte("to the old one")); err != nil {
		t.Fatal(err)
	}
	receive(t, old, ka, []byte("to the old one"))
	_ = old.Close()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.membersLocked(kb)) == 1 })
	hears := func(want Process, send func() error) {
		t.Helper()
		if err := send(); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-gone:
			if got != want {
				t.Fatalf("told of %x, want %x", got, want)
			}
		case <-time.After(waitBound):
			t.Fatal("the sender was not told")
		}
	}
	data := func() error { return a.Send(kb, []byte("lost")) }
	hears(process(1, 1), data)
	time.Sleep(goneEvery)
	hears(process(1, 1), func() error { return a.SendControl(kb, []byte("lost")) })
	to = process(9, 9)
	hears(to, data)
	if !silent(stranger, 200*time.Millisecond) || !silent(next, 200*time.Millisecond) {
		t.Fatal("a packet reached a process it does not name")
	}

	to = process(1, 1)
	w, _ := f.wss(s, ca, ga, nil)
	w.config.PeerProcess, w.config.Gone = a.config.PeerProcess, a.config.Gone
	connectWSS(t, w)
	hears(to, func() error { return w.Send(kb, []byte("lost")) })

	strangerGone := make(chan Process, 16)
	kd, cd := key.NewNode().Public(), certificate(t)
	gd := f.grant(kd, cd, "d")
	gd.AccountID = "account_b"
	outsider := sender(f.client(address, cd, gd), &to, strangerGone)
	connect(t, outsider)
	for _, send := range []func(key.NodePublic, []byte) error{outsider.Send, outsider.SendControl} {
		if err := send(kb, []byte("is it there?")); err != nil {
			t.Fatal(err)
		}
	}
	if err := outsider.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if len(strangerGone) != 0 {
		t.Fatal("somebody without a right to the peer was told about its processes")
	}

	_ = next.Close()
	eventually(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.membersLocked(kb)) == 0 })
	time.Sleep(goneEvery)
	if err := data(); err != nil {
		t.Fatal(err)
	}
	if err := a.Ping(t.Context()); err != nil { // the relay has read what came before it
		t.Fatal(err)
	}
	select {
	case p := <-gone:
		t.Fatalf("told that %x is gone although the peer is", p)
	case <-time.After(200 * time.Millisecond):
	}
}

// Past the cap goes first a connection whose process made a newer one, then the one that sent the longest time ago: an old process
// with an open stream stays, update after update.
func TestTheCapKeepsTheProcessThatStillSends(t *testing.T) {
	s, k := bareServer(), key.NewNode().Public()
	add := func(p Process, used time.Duration) (added, dropped *peerConn) {
		added = &peerConn{key: k, process: p}
		dropped = s.registerLocked(k, added)
		added.usedAt = time.Unix(0, 0).Add(used)
		return added, dropped
	}
	serving, _ := add(process(1, 1), 0)
	for n := byte(2); n < 12; n++ {
		serving.usedAt = time.Unix(0, 0).Add(time.Duration(n) * time.Hour)
		if _, dropped := add(process(n, 1), time.Duration(n)*time.Second); dropped == serving {
			t.Fatal("the process that sends was dropped")
		}
	}
	if len(s.membersLocked(k)) != maxRouteConnections {
		t.Fatalf("%d connections, want %d", len(s.membersLocked(k)), maxRouteConnections)
	}
	if again, dropped := add(process(1, 1), 100*time.Hour); dropped != serving || s.processLocked(k, process(1, 1)) != again {
		t.Fatal("the connection its process has left was not the one dropped")
	}
}
