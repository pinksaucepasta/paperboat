package derpquic

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"go4.org/mem"
	"tailscale.com/derp"
	"tailscale.com/types/key"
)

// meshNode is one relay of a two-relay fixture: its own node id, certificate (so its own pin) and UDP socket, sharing
// the grant signing key with the other so each verifies grants the other's carriers hold.
type meshNode struct {
	t      *testing.T
	f      *fixture
	server *Server
	mesh   *Mesh
	addr   string
	cert   tls.Certificate
	stop   func()
}

func (n *meshNode) peer() nodemesh.Peer {
	_, port, _ := net.SplitHostPort(n.addr)
	p, _ := strconv.Atoi(port)
	return nodemesh.Peer{NodeID: n.f.verifier.NodeID, Region: "test", Host: "127.0.0.1", Port: uint16(p), SPKISHA256: nodemesh.SPKIPin(n.cert.Leaf)}
}

// startMeshNode starts a relay with a mesh on address (a port again for a restart).
func startMeshNode(t *testing.T, f *fixture, address string) *meshNode {
	t.Helper()
	socket, err := net.ListenPacket("udp4", address)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(f.verifier)
	if err != nil {
		t.Fatal(err)
	}
	mesh, err := NewMesh(MeshConfig{Cert: f.tls.Certificates[0], RetryBase: 20 * time.Millisecond, RetryMax: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.SetMesh(mesh); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, socket, f.tls) }()
	eventually(t, func() bool { server.mu.Lock(); defer server.mu.Unlock(); return server.listener != nil })
	n := &meshNode{t: t, f: f, server: server, mesh: mesh, addr: socket.LocalAddr().String(), cert: f.tls.Certificates[0]}
	var once sync.Once
	n.stop = func() {
		once.Do(func() {
			cancel()
			server.Close()
			select {
			case <-done:
			case <-time.After(waitBound):
				t.Error("Serve did not stop")
			}
			server.Wait()
			socket.Close()
		})
	}
	t.Cleanup(n.stop)
	return n
}

// relayFixtures returns two fixtures of relays "relay" (dials) and "relay-b" (accepts), one grant signer.
func relayFixtures(t *testing.T) (*fixture, *fixture) {
	a := newFixture(t)
	b := *a
	b.verifier.NodeID = "relay-b"
	cert := certificate(t)
	b.tls = &tls.Config{Certificates: []tls.Certificate{cert}}
	b.roots = x509.NewCertPool()
	b.roots.AddCert(cert.Leaf)
	return a, &b
}

// meshPair starts both relays and links them; link false leaves the directories empty.
func meshPair(t *testing.T, link bool) (*meshNode, *meshNode) {
	t.Helper()
	fa, fb := relayFixtures(t)
	a, b := startMeshNode(t, fa, "127.0.0.1:0"), startMeshNode(t, fb, "127.0.0.1:0")
	if link {
		linkNodes(t, a, b)
	}
	return a, b
}

func linkNodes(t *testing.T, a, b *meshNode) {
	t.Helper()
	if err := b.mesh.SetPeers([]nodemesh.Peer{a.peer()}); err != nil {
		t.Fatal(err)
	}
	if err := a.mesh.SetPeers([]nodemesh.Peer{b.peer()}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return a.mesh.stats().Links == 1 && b.mesh.stats().Links == 1 })
}

func (m *Mesh) holder(k key.NodePublic) *meshLink {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if links := m.holders[k]; len(links) > 0 {
		return links[0].link
	}
	return nil
}

func (m *Mesh) holderCount() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.holders)
}

// pairedClients connects a client on a and one on b whose grants pair them (a dials, b accepts).
func pairedClients(t *testing.T, a, b *meshNode) (ka, kb key.NodePublic, ca, cb *Client) {
	t.Helper()
	ka, kb = key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ga, gb := a.f.grant(ka, certA, "a"), b.f.grant(kb, certB, "b")
	pairScopes(&ga, &gb)
	ca, cb = a.f.client(a.addr, certA, ga), b.f.client(b.addr, certB, gb)
	connect(t, ca)
	connect(t, cb)
	return ka, kb, ca, cb
}

func payloadOf(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + 3)
	}
	return b
}

// deliverEventually sends payload until the receiver gets it: the first packet of a flow is lost while the
// destination's relay fetches the sender's grant, and the transports above retransmit.
func deliverEventually(t *testing.T, from *Client, dst key.NodePublic, to *Client, src key.NodePublic, payload []byte) {
	t.Helper()
	got := make(chan error, 1)
	go func() {
		for {
			m, _, err := to.RecvDetail()
			if err != nil {
				got <- err
				return
			}
			if p, ok := m.(derp.ReceivedPacket); ok && p.Source == src && bytes.Equal(p.Data, payload) {
				got <- nil
				return
			}
		}
	}()
	tick, deadline := time.NewTicker(20*time.Millisecond), time.After(waitBound)
	defer tick.Stop()
	for {
		select {
		case err := <-got:
			if err != nil {
				t.Fatal(err)
			}
			return
		case <-tick.C:
			from.Send(dst, payload)
		case <-deadline:
			t.Fatal("packet was not delivered over the mesh")
		}
	}
}

// silent reports whether nothing arrives at c within d.
func silent(c *Client, d time.Duration) bool {
	got := make(chan struct{}, 1)
	go func() {
		if _, _, err := c.RecvDetail(); err == nil {
			got <- struct{}{}
		}
	}()
	select {
	case <-got:
		return false
	case <-time.After(d):
		return true
	}
}

func TestMeshForwardsPacketToHolderNode(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil && b.mesh.holder(ka) != nil })
	data := payloadOf(1312) // two fragments
	deliverEventually(t, ca, kb, cb, ka, data)
	deliverEventually(t, cb, ka, ca, kb, payloadOf(300))
	if got := a.server.Snapshot().BytesForwarded; got < 300 || b.server.Snapshot().BytesForwarded < uint64(len(data)) {
		t.Fatalf("each relay counts the payload it delivered: a=%d b=%d", got, b.server.Snapshot().BytesForwarded)
	}
	stats := a.mesh.stats()
	if stats.Forwarded == 0 || stats.BytesOut < uint64(len(data)) || b.mesh.stats().Accepted == 0 {
		t.Fatalf("mesh counters: a=%+v b=%+v", stats, b.mesh.stats())
	}
}

func TestMeshLocalWinsOverForward(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ga, gbA, gbB := a.f.grant(ka, certA, "a"), a.f.grant(kb, certB, "b"), b.f.grant(kb, certB, "b")
	pairScopes(&ga, &gbA)
	gbB.Memberships = gbA.Memberships
	ca := a.f.client(a.addr, certA, ga)
	localB := a.f.client(a.addr, certB, gbA)  // kb is connected here ...
	remoteB := b.f.client(b.addr, certB, gbB) // ... and on the other relay
	connect(t, ca)
	connect(t, localB)
	connect(t, remoteB)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deliverEventually(t, ca, kb, localB, ka, payloadOf(200))
	if !silent(remoteB, 300*time.Millisecond) || a.mesh.stats().Forwarded != 0 {
		t.Fatal("a packet for a locally connected peer went over the mesh")
	}
}

func TestMeshNeverReforwards(t *testing.T) {
	a, b := meshPair(t, true)
	_, _, ca, _ := pairedClients(t, a, b)
	x := key.NewNode().Public() // connected nowhere; each relay believes the other holds it
	a.mesh.mu.Lock()
	a.mesh.addHolderLocked(x, NewestProcess, a.mesh.links["relay-b"], time.Now())
	a.mesh.mu.Unlock()
	b.mesh.mu.Lock()
	b.mesh.addHolderLocked(x, NewestProcess, b.mesh.links["relay"], time.Now())
	b.mesh.mu.Unlock()
	eventually(t, func() bool { ca.Send(x, payloadOf(100)); return b.mesh.loopRefused.Load() > 0 })
	time.Sleep(200 * time.Millisecond)
	if b.mesh.forwarded.Load() != 0 || a.mesh.received.Load() != 0 {
		t.Fatalf("a packet that arrived over the mesh was forwarded again: b forwarded %d, a received %d", b.mesh.forwarded.Load(), a.mesh.received.Load())
	}
}

func TestMeshNeedGrantAuthorizesRemoteSender(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	b.mesh.mu.Lock()
	early := b.mesh.remote.list.Len()
	b.mesh.mu.Unlock()
	if early != 0 {
		t.Fatal("grant cached before any packet")
	}
	deliverEventually(t, ca, kb, cb, ka, payloadOf(500))
	b.mesh.mu.Lock()
	cached := b.mesh.remote.list.Len()
	b.mesh.mu.Unlock()
	if cached != 1 || b.mesh.drops[dropNoGrant].Load() == 0 {
		t.Fatalf("the first packet of a flow is dropped while the grant is fetched: cached %d, no-grant drops %d", cached, b.mesh.drops[dropNoGrant].Load())
	}
}

// Both sides renew their grants after a saved team policy moved the generation of their right, the host first. The relay
// that holds the other one's earlier grant asks for the new one, and has a sender that is behind told, also one that gets
// nothing back. It kept the first grant it had got, so two computers on two relays never reached each other again.
func TestMeshFollowsRenewedGrants(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	tokens := func(f *fixture, k key.NodePublic, cert tls.Certificate, direction string) (*atomic.Pointer[string], func(uint64)) {
		var token atomic.Pointer[string]
		renew := func(generation uint64) {
			g := f.grant(k, cert, "endpoint_"+direction)
			g.Generation = generation
			g.Memberships = []Scope{{ResourceKind: "machine_access", ResourceID: "machine", ResourceGeneration: generation, Capability: "terminal", Direction: direction, Port: 443, ExpiresAt: g.ExpiresAt}}
			signed := f.token(g)
			token.Store(&signed)
		}
		renew(1)
		return &token, renew
	}
	tokenA, renewA := tokens(a.f, ka, certA, "dial")
	tokenB, renewB := tokens(b.f, kb, certB, "accept")
	ca, cb := a.f.client(a.addr, certA, a.f.grant(ka, certA, "")), b.f.client(b.addr, certB, b.f.grant(kb, certB, ""))
	ca.config.Credential = func(context.Context) (string, error) { return *tokenA.Load(), nil }
	cb.config.Credential = func(context.Context) (string, error) { return *tokenB.Load(), nil }
	var told atomic.Bool
	ca.config.Outdated = func(uint64) { told.Store(true) }
	connect(t, ca)
	connect(t, cb)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil && b.mesh.holder(ka) != nil })
	deliverEventually(t, ca, kb, cb, ka, payloadOf(100))
	deliverEventually(t, cb, ka, ca, kb, payloadOf(200))
	if told.Load() {
		t.Fatal("told of a newer grant before there was one")
	}
	renewB(2)
	eventually(t, func() bool { _ = ca.Send(kb, payloadOf(1)); return told.Load() })
	renewA(2)
	deliverEventually(t, ca, kb, cb, ka, payloadOf(300))
	deliverEventually(t, cb, ka, ca, kb, payloadOf(400))
}

// Many computers send to another relay at the moment a policy is saved: their questions for grants fill the queue between the
// relays. The link stays, news of who is connected still gets through, and a question that was dropped is asked again.
func TestMeshLinkOutlivesAFullQueueOfGrantQuestions(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return b.mesh.holder(ka) != nil })
	link := b.mesh.holder(ka)
	stuck := &meshLink{m: b.mesh, peer: link.peer, conn: link.conn, ctrl: make(chan meshFrame, meshControlDepth)} // nothing writes it
	for range 2 * meshControlDepth {
		b.mesh.needGrant(stuck, key.NewNode().Public(), 0)
	}
	for range 100 {
		if err := b.mesh.answerNeed(stuck, meshFrame{Kind: meshNeedGrant, Key: KeyString(kb)}); err != nil {
			t.Fatal(err)
		}
	}
	stuck.send(meshFrame{Kind: meshPresent, Keys: []string{KeyString(kb)}})
	if link.conn.Context().Err() != nil || len(stuck.ctrl) != meshControlDepth/2+1 {
		t.Fatalf("link ended: %v, queued %d", link.conn.Context().Err(), len(stuck.ctrl))
	}
	b.mesh.needGrant(stuck, ka, 0) // dropped too
	deliverEventually(t, ca, kb, cb, ka, payloadOf(100))
	if b.mesh.holder(ka) != link {
		t.Fatal("the link was replaced")
	}
}

func TestMeshUnpairedSenderDropped(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ca := a.f.client(a.addr, certA, a.f.grant(ka, certA, "a")) // no memberships: not paired
	cb := b.f.client(b.addr, certB, b.f.grant(kb, certB, "b"))
	connect(t, ca)
	connect(t, cb)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	eventually(t, func() bool { ca.Send(kb, payloadOf(100)); return b.mesh.drops[dropUnpaired].Load() > 0 })
	if !silent(cb, 200*time.Millisecond) || b.server.Snapshot().BytesForwarded != 0 {
		t.Fatal("a sender not paired with the destination was delivered")
	}
}

func TestMeshPeerGonePropagates(t *testing.T) {
	a, b := meshPair(t, true)
	_, kb, _, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	cb.Close()
	eventually(t, func() bool { return a.mesh.holder(kb) == nil })
}

func TestMeshReconnectRefloodsAndClears(t *testing.T) {
	a, b := meshPair(t, true)
	_, kb, _, _ := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	if err := a.mesh.SetPeers(nil); err != nil { // the link ends: everything the peer held is cleared
		t.Fatal(err)
	}
	eventually(t, func() bool { return a.mesh.holderCount() == 0 && a.mesh.stats().Links == 0 })
	if err := a.mesh.SetPeers([]nodemesh.Peer{b.peer()}); err != nil { // the link returns: the snapshot refloods
		t.Fatal(err)
	}
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	// A link broken by the network (not by the directory) is redialled by itself.
	a.mesh.mu.RLock()
	l := a.mesh.links["relay-b"]
	a.mesh.mu.RUnlock()
	l.close()
	eventually(t, func() bool {
		a.mesh.mu.RLock()
		defer a.mesh.mu.RUnlock()
		n := a.mesh.links["relay-b"]
		return n != nil && n != l && a.mesh.holders[kb] != nil
	})
}

func TestMeshPinMismatchRefused(t *testing.T) {
	a, b := meshPair(t, false)
	wrong := b.peer()
	wrong.SPKISHA256 = nodemesh.SPKIPin(certificate(t).Leaf)
	if err := b.mesh.SetPeers([]nodemesh.Peer{a.peer()}); err != nil {
		t.Fatal(err)
	}
	if err := a.mesh.SetPeers([]nodemesh.Peer{wrong}); err != nil { // a dials b expecting another certificate
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	if a.mesh.stats().Links != 0 || b.mesh.stats().Links != 0 {
		t.Fatal("a link formed to a relay that does not present the pinned certificate")
	}
	// b's directory lacks a: b refuses a's correctly pinned dial.
	if err := a.mesh.SetPeers([]nodemesh.Peer{b.peer()}); err != nil {
		t.Fatal(err)
	}
	if err := b.mesh.SetPeers(nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond)
	// Only b's side: a registers its dial before b's refusal reaches it, so a redialling a shows a link for a few
	// milliseconds (1 in 100 at 500 ms with -race, a.Links=1 b.Links=0 every time).
	if b.mesh.stats().Links != 0 {
		t.Fatal("a relay outside the directory was accepted")
	}
}

func TestMeshDoesNotDoubleChargeAccountBudget(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deliverEventually(t, ca, kb, cb, ka, payloadOf(1000)) // the grant is cached now
	a.server.TakeAccountDemand()
	b.server.TakeAccountDemand()
	before := b.server.Snapshot().BytesForwarded
	const packets, size = 40, 1000
	for range packets {
		if err := ca.Send(kb, payloadOf(size)); err != nil {
			t.Fatal(err)
		}
	}
	// The ingress relay offers each datagram to the budget as it reads it, which can trail the delivery of the first half under load.
	var offered uint64
	t.Cleanup(func() { // eventually fails without the count; keep it for an ingress under-charge
		if t.Failed() && offered < packets*size {
			t.Logf("the ingress relay charged the account for %d of the %d bytes the sender offered", offered, packets*size)
		}
	})
	eventually(t, func() bool {
		offered += a.server.TakeAccountDemand()["account"].Offered
		return offered >= packets*size && b.server.Snapshot().BytesForwarded-before >= packets*size/2
	})
	if got := b.server.TakeAccountDemand()["account"].Offered; got >= packets*size/4 {
		t.Fatalf("the delivering relay charged the account budget again: %d", got)
	}
	if a.server.Snapshot().BytesForwarded != 0 {
		t.Fatal("transit bytes were counted as forwarded on the ingress relay")
	}
}

func TestMeshDrainKeepsForwardingUntilDeadline(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deadline := time.Now().Add(2 * time.Second)
	b.server.Drain(deadline)
	deliverEventually(t, ca, kb, cb, ka, payloadOf(200))
	if a.mesh.stats().Links != 1 || a.mesh.holder(kb) == nil {
		t.Fatal("a draining relay lost its link or withdrew its carriers before the deadline")
	}
	waitPastExpiry(t, deadline.Unix()+1)
	eventually(t, func() bool { return a.mesh.holder(kb) == nil }) // closeDrained withdrew everything
}

func TestMeshRestartRecovers(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb, ca, cb := pairedClients(t, a, b)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deliverEventually(t, ca, kb, cb, ka, payloadOf(200))
	addr, fb := b.addr, b.f
	b.stop()
	eventually(t, func() bool { return a.mesh.stats().Links == 0 && a.mesh.holderCount() == 0 })
	b = startMeshNode(t, fb, addr)
	if err := b.mesh.SetPeers([]nodemesh.Peer{a.peer()}); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return a.mesh.stats().Links == 1 })
	connect(t, cb)
	eventually(t, func() bool { return a.mesh.holder(kb) != nil })
	deliverEventually(t, ca, kb, cb, ka, payloadOf(300))
}

// randomPublic is a node key without the cost of generating a key pair (20,000 of them under -race).
func randomPublic() key.NodePublic {
	var raw [32]byte
	rand.Read(raw[:])
	return key.NodePublicFromRaw32(mem.B(raw[:]))
}

func TestMeshHolderMapBounded(t *testing.T) {
	m, err := NewMesh(MeshConfig{Cert: certificate(t)})
	if err != nil {
		t.Fatal(err)
	}
	m.holderLimit = 1000
	l := &meshLink{m: m}
	const peers, perFrame = 20000, 500
	announced := make([]string, peers)
	for i := range announced {
		announced[i] = KeyString(randomPublic())
	}
	for range 2 { // the same peers announce twice: a held key is not a new entry, an over-limit one is dropped each time
		for sent := 0; sent < peers; sent += perFrame {
			if err := m.handle(l, meshFrame{Kind: meshPresent, Keys: announced[sent : sent+perFrame]}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := m.holderCount(); got != 1000 || m.drops[dropHolderFull].Load() != 2*(peers-1000) {
		t.Fatalf("holder map holds %d entries after %d announcements twice, dropped %d", got, peers, m.drops[dropHolderFull].Load())
	}
	cache := newRemoteCache(100)
	for range peers {
		cache.put(&remoteSource{route: randomPublic()})
	}
	if cache.list.Len() != 100 || len(cache.index) != 100 {
		t.Fatalf("remote grant cache holds %d entries", cache.list.Len())
	}
}

func TestMeshQueueFullDrops(t *testing.T) {
	f := newFixture(t)
	s, err := NewServer(f.verifier)
	if err != nil {
		t.Fatal(err)
	}
	m, err := NewMesh(MeshConfig{Cert: f.tls.Certificates[0]})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMesh(m); err != nil {
		t.Fatal(err)
	}
	l := &meshLink{m: m, out: newSendQueue()}
	l.out.push(queued{packet: packet{data: make([]byte, sendQueueBytes-2)}}) // two bytes of room
	p, dst := &peerConn{key: key.NewNode().Public()}, key.NewNode().Public()
	s.peers[p.key], m.holders[dst] = p, []meshHolder{{link: l}}
	for range 5 {
		if !s.forwardLocked(p, dst, packet{peer: dst, data: []byte("x")}) {
			t.Fatal("a held destination is forwarded, queue full or not")
		}
	}
	if l.out.bytes != sendQueueBytes || m.drops[dropQueueFull].Load() != 3 || m.unreachable.Load() != 3 {
		t.Fatalf("queued %d bytes, dropped %d, unreachable %d", l.out.bytes, m.drops[dropQueueFull].Load(), m.unreachable.Load())
	}
}

// A peer finds the process it names on whichever of two linked relays it is, also after it has moved to the other one, and without a
// name the newest of both. Before, a relay that had a connection of the key kept every packet for it.
func TestLinkedRelaysFindTheProcess(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ga, gbA, gbB := a.f.grant(ka, certA, "a"), a.f.grant(kb, certB, "b"), b.f.grant(kb, certB, "b")
	pairScopes(&ga, &gbA)
	gbB.Memberships = gbA.Memberships
	var to Process
	gone := make(chan Process, 1024)
	ca := sender(a.f.client(a.addr, certA, ga), &to, gone)
	connect(t, ca)
	first, second := process(1, 1), process(2, 1)
	old, next := is(a.f.client(a.addr, certB, gbA), first), is(b.f.client(b.addr, certB, gbB), second)
	connect(t, old)
	connect(t, next)
	eventually(t, func() bool { return a.mesh.holds(kb, second) })
	to = second
	deliverEventually(t, ca, kb, next, ka, payloadOf(200))
	to = first
	deliverEventually(t, ca, kb, old, ka, payloadOf(201))
	to = NewestProcess
	deliverEventually(t, ca, kb, next, ka, payloadOf(202))
	if len(gone) != 0 {
		t.Fatalf("told that %x is gone", <-gone)
	}

	_ = old.Close()
	eventually(t, func() bool {
		a.server.mu.Lock()
		defer a.server.mu.Unlock()
		return len(a.server.membersLocked(kb)) == 0
	})
	to = first
	strangerGone := make(chan Process, 1024)
	kc, certC := key.NewNode().Public(), certificate(t)
	gc := a.f.grant(kc, certC, "c")
	gc.AccountID = "account_b"
	outsider := sender(a.f.client(a.addr, certC, gc), &to, strangerGone)
	connect(t, outsider)
	outsiderKnown := func() bool { // its grant is on the other relay, which judges it
		b.mesh.mu.Lock()
		defer b.mesh.mu.Unlock()
		return b.mesh.remote.get(remoteKey{kc, b.mesh.links["relay"]}, time.Now()) != nil
	}
	eventually(t, func() bool {
		if err := errors.Join(ca.Send(kb, payloadOf(203)), outsider.Send(kb, payloadOf(203)), outsider.SendControl(kb, payloadOf(203))); err != nil {
			t.Error(err)
			return true
		}
		return len(gone) > 0 && outsiderKnown()
	})
	if p := <-gone; p != first {
		t.Fatalf("told of %x", p)
	}
	for range 3 {
		if err := errors.Join(outsider.Send(kb, payloadOf(203)), outsider.SendControl(kb, payloadOf(203))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(strangerGone) != 0 {
		t.Fatal("somebody without a right to the peer was told about its processes over the other relay")
	}
	moved := is(b.f.client(b.addr, certB, gbB), first)
	connect(t, moved)
	eventually(t, func() bool { return a.mesh.holds(kb, first) })
	deliverEventually(t, ca, kb, moved, ka, payloadOf(204))
	_ = moved.Close()
	eventually(t, func() bool { return !a.mesh.holds(kb, first) && a.mesh.holds(kb, second) })
}

// The two processes of a machine are on two relays, and each relay vouches for its own: neither grant takes the other's place.
func TestARemoteSendersGrantsAreKeptPerRelay(t *testing.T) {
	cache, now := newRemoteCache(10), time.Now()
	one, two, route := &meshLink{}, &meshLink{}, randomPublic()
	for _, l := range []*meshLink{one, two} {
		cache.put(&remoteSource{route: route, via: l, expires: now.Add(time.Hour).Unix()})
	}
	cache.removeVia(one)
	if cache.get(remoteKey{route, one}, now) != nil || cache.get(remoteKey{route, two}, now) == nil || cache.list.Len() != 1 {
		t.Fatal("a broken link took the other relay's grant along, or left its own")
	}
}

// A receiver learns which process of the peer sent a packet, on the same relay and on a linked one, and turns away what it does not
// want: both have one discovery key.
func TestAPacketSaysWhichProcessSentIt(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ga, gbA, gbB := a.f.grant(ka, certA, "a"), a.f.grant(kb, certB, "b"), b.f.grant(kb, certB, "b")
	pairScopes(&ga, &gbA)
	gbB.Memberships = gbA.Memberships
	first, second := process(1, 1), process(2, 1)
	ca := a.f.client(a.addr, certA, ga)
	var turnedAway atomic.Int32
	ca.config.Accept = func(peer key.NodePublic, from Process, data []byte) bool {
		want := first
		if len(data) >= 300 {
			want = second
		}
		if peer != kb || from != want {
			t.Errorf("%d bytes came from process %x of %s, want %x", len(data), from, peer.ShortString(), want)
		}
		if len(data)%100 != 0 {
			return true
		}
		turnedAway.Add(1)
		return false
	}
	connect(t, ca)
	old, next := is(a.f.client(a.addr, certB, gbA), first), is(b.f.client(b.addr, certB, gbB), second)
	connect(t, old)
	connect(t, next)
	eventually(t, func() bool { return a.mesh.holds(kb, second) && b.mesh.holder(ka) != nil })
	for i, c := range []*Client{old, next} {
		deliverEventually(t, c, ka, ca, kb, payloadOf(201+100*i))
		for _, send := range []func(key.NodePublic, []byte) error{c.Send, c.SendControl} {
			if err := send(ka, payloadOf(200+100*i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	go func() {
		for {
			m, _, err := ca.RecvDetail()
			if err != nil {
				return
			}
			if p, ok := m.(derp.ReceivedPacket); ok && len(p.Data)%100 == 0 {
				t.Error("a packet that was turned away came through")
			}
		}
	}()
	eventually(t, func() bool { return turnedAway.Load() == 4 })
}

// Of three linked relays one loses a machine's process without noticing, and the process connects to the next: packets follow it at
// once, and back again. Before, they went to the lost relay until its idle timeout, 45 s. A relay linked anew tells what it holds, not
// since when, so that never counts for later.
func TestPacketsFollowAProcessToItsLastRelay(t *testing.T) {
	m, err := NewMesh(MeshConfig{Cert: certificate(t)})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	s, err := NewServer(f.verifier)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMesh(m); err != nil {
		t.Fatal(err)
	}
	k, p, sender := randomPublic(), process(1, 1), &peerConn{key: randomPublic()}
	s.peers[sender.key] = sender
	links := map[string]*meshLink{}
	for _, name := range []string{"b", "c", "d"} {
		links[name] = &meshLink{m: m, out: newSendQueue()}
	}
	says := func(name, kind string) {
		t.Helper()
		if err := m.handle(links[name], meshFrame{Kind: kind, Keys: []string{presenceName(k, p)}}); err != nil {
			t.Fatal(err)
		}
	}
	goes := func(what, want string) {
		t.Helper()
		for _, named := range []Process{p, NewestProcess} {
			if !s.forwardLocked(sender, k, packet{peer: k, process: named, data: []byte("x")}) {
				t.Fatalf("%s: not forwarded", what)
			}
			for name, l := range links {
				if _, ok := l.out.pop(); ok != (name == want) {
					t.Fatalf("%s: relay %s got the packet for %x: %v, want it on %s", what, name, named, ok, want)
				}
			}
		}
	}
	says("b", meshPresent)
	goes("one relay", "b")
	says("c", meshPresent)
	goes("b lost it", "c")
	says("b", meshPresent)
	goes("back on b", "b")
	says("d", meshSnapshot)
	goes("d was linked anew", "b")
	says("b", meshGone)
	goes("b noticed", "c")
}

// The same when the relay that lost the process is the sender's own; once the process sends there again, it is there.
func TestPacketsFollowAProcessThatLeftThisRelay(t *testing.T) {
	a, b := meshPair(t, true)
	ka, kb := key.NewNode().Public(), key.NewNode().Public()
	certA, certB := certificate(t), certificate(t)
	ga, gbA, gbB := a.f.grant(ka, certA, "a"), a.f.grant(kb, certB, "b"), b.f.grant(kb, certB, "b")
	pairScopes(&ga, &gbA)
	gbB.Memberships = gbA.Memberships
	to := process(1, 1)
	ca := sender(a.f.client(a.addr, certA, ga), &to, make(chan Process, 1024))
	connect(t, ca)
	here := is(a.f.client(a.addr, certB, gbA), to)
	connect(t, here)
	deliverEventually(t, ca, kb, here, ka, payloadOf(200))
	there := is(b.f.client(b.addr, certB, gbB), to) // the connection here is not ended, as when its network is gone
	connect(t, there)
	eventually(t, func() bool { return a.mesh.holds(kb, to) })
	deliverEventually(t, ca, kb, there, ka, payloadOf(201))
	if err := here.Send(ka, payloadOf(202)); err != nil {
		t.Fatal(err)
	}
	receive(t, ca, kb, payloadOf(202))
	deliverEventually(t, ca, kb, here, ka, payloadOf(203))
}
