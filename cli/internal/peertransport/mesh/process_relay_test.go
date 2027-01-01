package mesh

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/derpquic"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/disco"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/filter"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/magicsock"
)

// testRelay carries packets between engines of this process by the rules of shared/derpquic: to the process a packet names, with the
// name of the one that sent it.
type testRelay struct {
	mu    sync.Mutex
	conns []*testCarrier
	late  bool // answers and discovery messages wait until deliver; sessions pass
	wait  []func()
}

// deliver hands out in order what waited, and nothing waits any more.
func (r *testRelay) deliver() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, one := range r.wait {
		one()
	}
	r.late, r.wait = false, nil
}

type testCarrier struct {
	relay     *testRelay
	region    tailcfg.DERPRegionID
	key       key.NodePublic
	processes PeerProcesses
	receive   chan derp.ReceivedPacket
	closed    chan struct{}
	once      sync.Once
}

func (r *testRelay) factory(k key.NodePrivate, region func() *tailcfg.DERPRegion, processes PeerProcesses) magicsock.DERPCarrier {
	c := &testCarrier{relay: r, region: region().RegionID, key: k.Public(), processes: processes, receive: make(chan derp.ReceivedPacket, 256), closed: make(chan struct{})}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.conns = append(r.conns, c)
	return c
}

func (c *testCarrier) Send(peer key.NodePublic, b []byte) error {
	to := c.processes.Of(peer, b)
	c.relay.mu.Lock()
	defer c.relay.mu.Unlock()
	var found []*testCarrier
	for _, q := range c.relay.conns {
		switch {
		case q.key != peer || q.region != c.region:
		case to == derpquic.AllProcesses || q.processes.Own == to:
			found = append(found, q)
		case to == derpquic.NewestProcess && (len(found) == 0 || slices.Compare(q.processes.Own[:4], found[0].processes.Own[:4]) >= 0):
			found = []*testCarrier{q}
		}
	}
	b = slices.Clone(b)
	arrive := func() {
		for _, q := range found {
			if q.processes.Accept == nil || q.processes.Accept(c.key, c.processes.Own, b) {
				select {
				case q.receive <- derp.ReceivedPacket{Source: c.key, Data: b}:
				default:
				}
			}
		}
	}
	if c.relay.late && (IsMeowedPacket(b) || disco.LooksLikeDiscoWrapper(b)) {
		c.relay.wait = append(c.relay.wait, arrive)
	} else {
		arrive()
	}
	return nil
}

func (c *testCarrier) RecvDetail() (derp.ReceivedMessage, int, error) {
	select {
	case <-c.closed:
		return nil, 1, net.ErrClosed
	case p := <-c.receive:
		return p, 1, nil
	}
}

func (c *testCarrier) Close() error {
	c.once.Do(func() {
		close(c.closed)
		c.relay.mu.Lock()
		defer c.relay.mu.Unlock()
		c.relay.conns = slices.DeleteFunc(c.relay.conns, func(q *testCarrier) bool { return q == c })
	})
	return nil
}
func (c *testCarrier) Connect(context.Context) error { return nil }
func (c *testCarrier) NotePreferred(bool)            {}
func (c *testCarrier) SendPong([8]byte) error        { return nil }
func (c *testCarrier) Ping(context.Context) error    { return nil }
func (c *testCarrier) Connected() bool               { return true }
func (c *testCarrier) LocalAddr() (netip.AddrPort, error) {
	return netip.MustParseAddrPort("127.0.0.1:1"), nil
}

// updatedPair is a computer and a machine that has several processes on one testRelay, each answering every packet with its name.
type updatedPair struct {
	t                    *testing.T
	relay                *testRelay
	clientKey, hostKey   key.NodePrivate
	clientAddr, hostAddr netip.Addr
	processes            string
	client               *Server
	clientPort           fixedPort
}

// fixedPort gives every engine that is started with it the UDP port of the first one, as a computer's pb has after a crash.
type fixedPort struct{ port *atomic.Uint32 }

func (f fixedPort) ListenPacket(ctx context.Context, network, address string) (net.PacketConn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if network != "udp4" {
		return new(net.ListenConfig).ListenPacket(ctx, network, address)
	}
	conn, err := new(net.ListenConfig).ListenPacket(ctx, network, net.JoinHostPort(host, strconv.Itoa(int(f.port.Load()))))
	if err == nil {
		f.port.Store(uint32(conn.LocalAddr().(*net.UDPAddr).Port))
	}
	return conn, err
}

func testRegions(ids ...tailcfg.DERPRegionID) (regions []*tailcfg.DERPRegion) {
	for _, id := range ids {
		name := strconv.Itoa(int(id))
		regions = append(regions, &tailcfg.DERPRegion{RegionID: id, RegionCode: name, Nodes: []*tailcfg.DERPNode{{Name: name, RegionID: id, HostName: "relay.example.test", STUNPort: -1}}})
	}
	return regions
}

func newUpdatedPair(t *testing.T) *updatedPair {
	p := &updatedPair{t: t, relay: &testRelay{}, clientKey: key.NewNode(), hostKey: key.NewNode(), processes: filepath.Join(t.TempDir(), "processes"),
		clientAddr: netip.MustParseAddr("fd7a:115c:a1e0::91"), hostAddr: netip.MustParseAddr("fd7a:115c:a1e0::92"), clientPort: fixedPort{new(atomic.Uint32)}}
	p.startClient(1)
	return p
}

// startClient starts the computer's engine, its process with this number.
func (p *updatedPair) startClient(number uint32) {
	p.t.Helper()
	p.client = p.start(&Server{Key: p.clientKey, LocalAddr: p.clientAddr, AllowedPeers: map[key.NodePublic]netip.Addr{p.hostKey.Public(): p.hostAddr}, Process: number, TestOnlyPacketListener: p.clientPort}, 1, 2)
}

// start starts s on these relays, the first is its home.
func (p *updatedPair) start(s *Server, relays ...tailcfg.DERPRegionID) *Server {
	p.t.Helper()
	s.DERPCarrierFactory = p.relay.factory
	if err := s.SetRelayRegions(testRegions(relays...)); err != nil {
		p.t.Fatal(err)
	}
	if err := s.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = s.Close() })
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if err := s.PrepareRelay(ctx, relays[0]); err != nil {
		p.t.Fatal(err)
	}
	return s
}

// process starts the machine's process with this number, which knows the computer from its signed contact.
func (p *updatedPair) process(number uint32, name string) *Server {
	p.t.Helper()
	return p.processAt(number, name, 1)
}

func (p *updatedPair) processAt(number uint32, name string, relay tailcfg.DERPRegionID) *Server {
	p.t.Helper()
	s := p.start(&Server{Key: p.hostKey, LocalAddr: p.hostAddr, AllowedPeers: map[key.NodePublic]netip.Addr{p.clientKey.Public(): p.clientAddr}, Process: number, ProcessDir: p.processes,
		ServedUDPPorts: []filter.PortRange{{First: 443, Last: 443}}, OnUDP: func(uint16) func(ConnPacketConn) {
			return func(c ConnPacketConn) {
				defer c.Close()
				var buffer [64]byte
				for {
					n, err := c.Read(buffer[:])
					if err != nil {
						return
					}
					if string(buffer[:n]) == "go on" { // it sends by itself, as a stream's keepalive does
						go func() {
							for {
								if _, err := c.Write([]byte(name)); err != nil {
									return
								}
								time.Sleep(200 * time.Millisecond)
							}
						}()
					}
					if _, err := c.Write([]byte(name)); err != nil {
						return
					}
				}
			}
		}}, relay)
	p.renew(s, 0)
	return s
}

// renew gives a process of the machine the computer's contact again, with another address each time it changes.
func (p *updatedPair) renew(s *Server, change uint16) {
	p.t.Helper()
	contact := PeerContact{Disco: p.client.lb.discoPublic()}
	if change != 0 {
		contact.Endpoints = []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("192.0.2.30"), change)}
	}
	if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{p.clientKey.Public(): contact}); err != nil {
		p.t.Fatal(err)
	}
}

// contact gives the computer the machine's contact: the addresses of s, on this relay.
func (p *updatedPair) contact(s *Server, relay tailcfg.DERPRegionID) {
	p.t.Helper()
	contact := PeerContact{Disco: s.lb.discoPublic(), Endpoints: restartPeerEndpoints(p.t, s), Home: relay}
	if err := p.client.SetPeerContacts(map[key.NodePublic]PeerContact{p.hostKey.Public(): contact}); err != nil {
		p.t.Fatal(err)
	}
}

// forgets waits until a process of the machine has forgotten the computer.
func (p *updatedPair) forgets(what string, s *Server, within time.Duration) {
	p.t.Helper()
	for deadline := time.Now().Add(within); p.has(s); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			p.t.Fatalf("%s: the old process did not forget the computer within %s", what, within)
		}
	}
}

// has reports whether a process of the machine knows the computer.
func (p *updatedPair) has(s *Server) bool {
	s.lb.mu.Lock()
	defer s.lb.mu.Unlock()
	return s.lb.clients[p.clientKey.Public()] != nil
}

func (p *updatedPair) dial() ConnPacketConn {
	p.t.Helper()
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	c, err := p.client.DialAuthorizedUDP(ctx, p.hostKey.Public(), discoPrivateForNode(p.hostKey).Public(), netip.AddrPortFrom(p.hostAddr, 443))
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = c.Close() })
	return c
}

func (p *updatedPair) answers(what string, c ConnPacketConn, want string, within time.Duration) {
	p.t.Helper()
	var buffer [64]byte
	for deadline := time.Now().Add(within); ; {
		_ = c.SetDeadline(time.Now().Add(500 * time.Millisecond))
		if _, err := c.Write([]byte("who")); err == nil {
			if n, err := c.Read(buffer[:]); err == nil {
				if got := string(buffer[:n]); got != want {
					p.t.Fatalf("%s: %q answered, want %q", what, got, want)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s: %q did not answer within %s\n%s", what, want, within, p.client.DebugPeerPath(p.hostKey.Public()))
		}
	}
}

// knows reports whether the computer has an address of s, by its UDP port.
func (p *updatedPair) knows(s *Server) bool {
	p.t.Helper()
	path := p.client.DebugPeerPath(p.hostKey.Public())
	for _, at := range restartPeerEndpoints(p.t, s) {
		if strings.Contains(path, "<li>"+at.String()+":") || strings.Contains(path, "<li><b>"+at.String()+"</b>") {
			return true
		}
	}
	return false
}

// A stream is open on a direct path to a machine's old process while the new one starts beside it and tells every computer it knows
// its addresses, over the relay. They led the direct path to the new process, which cannot read the stream: it hung. After the last
// stream has ended the next one goes to the new process, also on the direct path, and there the old one's news lead nobody back.
func TestTheOtherProcessLeadsNoDirectPathAway(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.process(7, "old")
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	direct := func(s *Server) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); !p.knows(s); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("the computer never learned the addresses of its process\n%s", p.client.DebugPeerPath(p.hostKey.Public()))
			}
		}
	}
	direct(old)

	next := p.process(8, "new")
	restartPeerEndpoints(t, next)
	for range 5 {
		next.lb.advertiseEndpoints() // as when its addresses change
		time.Sleep(200 * time.Millisecond)
		p.answers("the open stream beside a new process", stream, "old", time.Second)
	}
	if p.knows(next) {
		t.Fatal("the new process led the open stream's path to itself")
	}

	_ = stream.Close()
	moved := p.dial()
	p.answers("a stream after the last one ended", moved, "new", 5*time.Second)
	direct(next)
	for range 5 {
		old.lb.advertiseEndpoints()
		time.Sleep(200 * time.Millisecond)
		p.answers("the stream to the new process", moved, "new", time.Second)
	}
	if p.knows(old) {
		t.Fatal("the old process led a computer that had left back to itself")
	}
}

// The new process is killed without a goodbye while the old one serves: relays still hold its connection. The open stream goes on, a
// new one beside it opens, and so does one of a computer that has no process yet: the old one answers what is asked of all.
func TestTheOldProcessServesAfterTheNewOneWasKilled(t *testing.T) {
	p := newUpdatedPair(t)
	p.process(7, "old")
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	p.relay.mu.Lock()
	p.relay.conns = append(p.relay.conns, &testCarrier{relay: p.relay, region: 1, key: p.hostKey.Public(), processes: PeerProcesses{Own: newStartID(8)}, receive: make(chan derp.ReceivedPacket)})
	p.relay.mu.Unlock()
	p.answers("the open stream", stream, "old", time.Second)
	beside := p.dial()
	p.answers("a new stream beside it", beside, "old", 5*time.Second)
	_, _ = stream.Close(), beside.Close()
	p.client.InvalidateAuthorizedPeer(p.hostKey.Public())
	p.client.peerReadyMu.Lock()
	delete(p.client.peerStarts, p.hostKey.Public())
	p.client.peerReadyMu.Unlock()
	p.answers("a computer without a process", p.dial(), "old", 5*time.Second)
}

// A computer leaves the old process with its next stream while the machine's relay is closed at it, as after a minute on a direct path:
// the goodbye arrives all the same. It lasts: a renewed configuration does not bring the computer back, and the old process neither pings
// it nor answers. Only its own question does.
func TestAGoodbyeArrivesAndLasts(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.processAt(7, "old", 2)
	p.contact(old, 2)
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	next := p.processAt(8, "new", 2)
	p.contact(next, 2)
	p.answers("the open stream", stream, "old", time.Second)
	_ = stream.Close()
	for _, relays := range [][]tailcfg.DERPRegionID{{1}, {1, 2}} {
		if err := p.client.SetRelayRegions(testRegions(relays...)); err != nil {
			t.Fatal(err)
		}
	}
	if p.client.lb.sys.MagicSock.Get().DERPConnected(2) {
		t.Fatal("the machine's relay is still open at the computer")
	}
	moved := p.dial()
	p.answers("the next stream", moved, "new", 5*time.Second)
	p.forgets("the next stream", old, 5*time.Second)
	for change := range uint16(5) {
		p.renew(old, change+1)
		old.lb.advertiseEndpoints()
		time.Sleep(200 * time.Millisecond)
		p.answers("after a renewed configuration", moved, "new", time.Second)
	}
	if p.has(old) || p.knows(old) {
		t.Fatal("a renewed configuration brought the computer back to the old process")
	}
	if !old.lb.onMeow(p.clientKey.Public(), p.client.lb.discoPublic()) || !p.has(old) {
		t.Fatal("the computer's own question does not bring it back")
	}
}

// A computer's pb crashes with a stream open to the old process, on a direct path, and is back on the same port. The old process still
// sends. The new pb's streams go to the new process, and the old one, which hears nothing of its stream any more, forgets the computer.
func TestAComputerThatCrashedIsLeftAlone(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.process(7, "old")
	p.contact(old, 1)
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	if _, err := stream.Write([]byte("go on")); err != nil {
		t.Fatal(err)
	}
	next := p.process(8, "new")
	if err := p.client.Close(); err != nil {
		t.Fatal(err)
	}
	port := p.clientPort.port.Load()
	p.startClient(2)
	if again := p.clientPort.port.Load(); port == 0 || again != port {
		t.Fatalf("the computer is back on port %d, had %d", again, port)
	}
	p.contact(next, 1)
	p.answers("a stream after the crash", p.dial(), "new", 15*time.Second) // until the old process has forgotten it, and its last answer to a ping is not trusted any more
	p.forgets("after the crash", old, 2*leftSilence)
	time.Sleep(7 * time.Second) // a path that was answered is trusted for 6.5 s
	again := p.dial()
	for range 5 {
		p.answers("later", again, "new", 2*time.Second)
		time.Sleep(200 * time.Millisecond)
	}
}

// The computer is updated itself: its older process has a stream open to the machine's old one while its new process says goodbye. The
// stream is heard, so it stays, and it is forgotten once it is silent.
func TestAGoodbyeLeavesAnotherLivingEngineAlone(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.process(7, "old")
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	left := make(chan struct{})
	go func() {
		defer close(left)
		old.peerLeft(p.clientKey.Public(), meowPing{start: newStartID(2), keep: newStartID(8), left: true})
	}()
	more := make(chan struct{})
	go func() { // one goodbye waits, the others are dropped
		defer close(more)
		time.Sleep(leftSilence / 4)
		for range 1000 {
			old.peerLeft(p.clientKey.Public(), meowPing{start: newStartID(2), keep: newStartID(8), left: true})
		}
	}()
	for began := time.Now(); time.Since(began) < 2*leftSilence; time.Sleep(200 * time.Millisecond) {
		p.answers("the older process's stream", stream, "old", time.Second)
	}
	select {
	case <-more:
	default:
		t.Fatal("a second goodbye waits beside the first")
	}
	if !p.has(old) {
		t.Fatal("a goodbye of the computer's new process ended its older one's stream")
	}
	select {
	case <-left:
	case <-time.After(2 * leftSilence):
		t.Fatal("the silent stream keeps the computer")
	}
	if p.has(old) {
		t.Fatal("the computer is still known")
	}
}

// Both sides are being updated: the computer's new process said goodbye to the machine's old one, and then the network was gone for longer
// than leftSilence. The older process's open stream goes on afterwards, and so does a new one beside it, which the machine's new process
// sends to the old one.
func TestAStreamOutlivesAGoodbyeAndAGap(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.process(7, "old")
	p.contact(old, 1)
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	next := p.process(8, "new")
	for what, after := range map[string]func() ConnPacketConn{"the open stream": func() ConnPacketConn { return stream }, "a new stream beside it": p.dial} {
		old.peerLeft(p.clientKey.Public(), meowPing{start: newStartID(2), keep: next.startID, left: true}) // ends after the silence
		if p.has(old) {
			t.Fatal("the old process did not forget the silent computer")
		}
		p.answers(what, after(), "old", 25*time.Second) // a new session is asked for after 15 s without an answer
	}
}

// A computer that knows no process of the machine yet has only the old one's address, and the relay is slow: a direct answer lets its
// first stream open, to the old process, and the new process's answer comes first from the relay. The stream's process is noted all the
// same, the new one's addresses lead nobody away, and the next stream goes where the first is.
func TestTheFirstStreamDecidesBeforeAnyAnswer(t *testing.T) {
	p := newUpdatedPair(t)
	p.relay.mu.Lock()
	p.relay.late = true
	p.relay.mu.Unlock()
	old := p.process(7, "old")
	next := p.process(8, "new")
	restartPeerEndpoints(t, next)
	p.contact(old, 1)
	stream := p.dial()
	p.answers("the first stream", stream, "old", 5*time.Second)
	p.relay.deliver()
	next.lb.advertiseEndpoints()
	process := func() [meowNonceLen]byte {
		p.client.peerReadyMu.Lock()
		defer p.client.peerReadyMu.Unlock()
		return p.client.peerStarts[p.hostKey.Public()]
	}
	for deadline := time.Now().Add(5 * time.Second); process() != old.startID; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the computer has process %x, its stream is with %x", process(), old.startID)
		}
	}
	for range 5 {
		next.lb.advertiseEndpoints()
		time.Sleep(200 * time.Millisecond)
		p.answers("the first stream after the answers", stream, "old", time.Second)
	}
	if p.knows(next) {
		t.Fatal("the new process led the first stream's path to itself")
	}
	p.answers("a stream beside it", p.dial(), "old", 5*time.Second)
}

// Right after an update the computer knows only the old process's addresses, on a direct path. Its next stream works there at once, and
// goes to the new process once the new addresses have come.
func TestAStreamBeforeTheNewAddressesArePublished(t *testing.T) {
	p := newUpdatedPair(t)
	old := p.process(7, "old")
	p.contact(old, 1)
	stream := p.dial()
	p.answers("before the update", stream, "old", 5*time.Second)
	_ = stream.Close()
	next := p.process(8, "new")
	early := p.dial()
	p.answers("right after the update", early, "old", time.Second)
	_ = early.Close()
	p.contact(next, 1)
	p.answers("the new addresses are there", p.dial(), "new", 5*time.Second)
}

// quietConn receives without a network.
type quietConn struct{ net.UDPConn }

func (*quietConn) ReadFrom(b []byte) (int, net.Addr, error) { return len(b), nil, nil }

// What noting a received packet costs (heardConn), for one flow and for one per processor with one peer each.
func BenchmarkNoteReceivedPacket(b *testing.B) {
	run := func(b *testing.B, flows bool) {
		s := &Server{}
		var packet [1312]byte
		b.RunParallel(func(pb *testing.PB) {
			var c ConnPacketConn = &quietConn{}
			if flows {
				c = s.trackFlow(key.NewNode().Public(), c)
			}
			for pb.Next() {
				if _, _, err := c.ReadFrom(packet[:]); err != nil {
					b.Error(err)
					return
				}
			}
		})
	}
	b.Run("without", func(b *testing.B) { run(b, false) })
	b.Run("noted", func(b *testing.B) { run(b, true) })
}
