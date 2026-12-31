package mesh

import (
	"context"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/filter"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/magicsock"
)

// testRelay carries packets between engines of this process by the rules of relay/derpquic: to the process a packet names, with the
// name of the one that sent it.
type testRelay struct {
	mu    sync.Mutex
	conns []*testCarrier
}

type testCarrier struct {
	relay     *testRelay
	key       key.NodePublic
	processes PeerProcesses
	receive   chan derp.ReceivedPacket
	closed    chan struct{}
	once      sync.Once
}

func (r *testRelay) factory(k key.NodePrivate, _ func() *tailcfg.DERPRegion, processes PeerProcesses) magicsock.DERPCarrier {
	c := &testCarrier{relay: r, key: k.Public(), processes: processes, receive: make(chan derp.ReceivedPacket, 256), closed: make(chan struct{})}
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
		case q.key != peer:
		case to == derpquic.AllProcesses || q.processes.Own == to:
			found = append(found, q)
		case to == derpquic.NewestProcess && (len(found) == 0 || slices.Compare(q.processes.Own[:4], found[0].processes.Own[:4]) >= 0):
			found = []*testCarrier{q}
		}
	}
	for _, q := range found {
		if q.processes.Accept == nil || q.processes.Accept(c.key, c.processes.Own, b) {
			select {
			case q.receive <- derp.ReceivedPacket{Source: c.key, Data: slices.Clone(b)}:
			default:
			}
		}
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
}

func newUpdatedPair(t *testing.T) *updatedPair {
	p := &updatedPair{t: t, relay: &testRelay{}, clientKey: key.NewNode(), hostKey: key.NewNode(), processes: filepath.Join(t.TempDir(), "processes"),
		clientAddr: netip.MustParseAddr("fd7a:115c:a1e0::91"), hostAddr: netip.MustParseAddr("fd7a:115c:a1e0::92")}
	p.client = p.start(&Server{Key: p.clientKey, LocalAddr: p.clientAddr, AllowedPeers: map[key.NodePublic]netip.Addr{p.hostKey.Public(): p.hostAddr}, Process: 1})
	return p
}

func (p *updatedPair) start(s *Server) *Server {
	p.t.Helper()
	s.DERPCarrierFactory = p.relay.factory
	s.Region = &tailcfg.DERPRegion{RegionID: 1, RegionCode: "test", Nodes: []*tailcfg.DERPNode{{Name: "1", RegionID: 1, HostName: "relay.example.test", STUNPort: -1}}}
	if err := s.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { _ = s.Close() })
	ctx, cancel := context.WithTimeout(p.t.Context(), 10*time.Second)
	defer cancel()
	if err := s.PrepareRelay(ctx, 1); err != nil {
		p.t.Fatal(err)
	}
	return s
}

// process starts the machine's process with this number, which knows the computer from its signed contact.
func (p *updatedPair) process(number uint32, name string) *Server {
	p.t.Helper()
	s := p.start(&Server{Key: p.hostKey, LocalAddr: p.hostAddr, AllowedPeers: map[key.NodePublic]netip.Addr{p.clientKey.Public(): p.clientAddr}, Process: number, ProcessDir: p.processes,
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
		}})
	if err := s.SetPeerContacts(map[key.NodePublic]PeerContact{p.clientKey.Public(): {Disco: p.client.lb.discoPublic()}}); err != nil {
		p.t.Fatal(err)
	}
	return s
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
	p.relay.conns = append(p.relay.conns, &testCarrier{relay: p.relay, key: p.hostKey.Public(), processes: PeerProcesses{Own: newStartID(8)}, receive: make(chan derp.ReceivedPacket)})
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
