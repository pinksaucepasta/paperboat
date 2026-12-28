package edgehttp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"github.com/quic-go/quic-go"
)

type moveLinkCert struct {
	cert tls.Certificate
	pin  string
}

func newMoveLinkCert(t *testing.T) moveLinkCert {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "edge carrier"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return moveLinkCert{
		cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key},
		pin:  nodemesh.SPKIPin(leaf),
	}
}

type moveRoutableConn struct {
	*net.TCPConn
	ip net.IP
}

func (c moveRoutableConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: c.ip, Port: c.TCPConn.RemoteAddr().(*net.TCPAddr).Port}
}

type moveRoutableListener struct {
	net.Listener
	ip net.IP
}

func (l moveRoutableListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return moveRoutableConn{TCPConn: conn.(*net.TCPConn), ip: l.ip}, nil
}

type moveSource struct {
	mu         sync.Mutex
	region     string
	peers      []nodemesh.Peer
	seed       map[string][]string
	workspaces map[string]string
}

func (s *moveSource) setOwned(workspace string, keys []string, nodeIDs ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seed == nil {
		s.seed = map[string][]string{}
		s.workspaces = map[string]string{}
	}
	for _, k := range keys {
		s.seed[k] = append([]string(nil), nodeIDs...)
		if workspace != "" {
			s.workspaces[k] = workspace
		}
	}
}

func (s *moveSource) Peers(context.Context) (nodemesh.PeersResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return nodemesh.PeersResponse{Region: s.region, Peers: append([]nodemesh.Peer(nil), s.peers...)}, nil
}

func (s *moveSource) Holders(_ context.Context, page string, limit int) (nodemesh.HoldersResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.seed))
	for name := range s.seed {
		if name > page {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	var resp nodemesh.HoldersResponse
	for i, name := range names {
		if i == limit {
			resp.Next = names[i-1]
			break
		}
		resp.Holders = append(resp.Holders, nodemesh.Holder{
			Name:      name,
			NodeIDs:   append([]string(nil), s.seed[name]...),
			Workspace: s.workspaces[name],
		})
	}
	return resp, nil
}

type moveNode struct {
	id        string
	region    string
	link      moveLinkCert
	linkLn    net.Listener
	linkPort  uint16
	authority *publicTCPAuthorityFixture
	routes    *DataCarrierRouteRegistry
	p         *PublicTCPListeners
	src       *moveSource
	mesh      *forward.Mesh
}

func (n *moveNode) Held() []string {
	decisions, err := n.authority.Snapshot(context.Background())
	if err != nil {
		return nil
	}
	return n.routes.HeldFromDecisions(decisions)
}

func newMoveNode(t *testing.T, id, region string, entries []string, visitorIP net.IP, byWorkspace bool) *moveNode {
	t.Helper()
	linkLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = routes.Close() })
	authority := &publicTCPAuthorityFixture{}
	p, err := NewPublicTCPListeners(PublicTCPListenerConfig{
		ListenHost: "127.0.0.1",
		Authority:  authority,
		Routes:     routes,
		Interval:   100 * time.Millisecond,
		Entries:    func() []string { return entries },
		Listen: func(network, address string) (net.Listener, error) {
			ln, err := net.Listen(network, address)
			if err != nil {
				return nil, err
			}
			return moveRoutableListener{Listener: ln, ip: visitorIP}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	n := &moveNode{
		id:        id,
		region:    region,
		link:      newMoveLinkCert(t),
		linkLn:    linkLn,
		linkPort:  uint16(linkLn.Addr().(*net.TCPAddr).Port),
		authority: authority,
		routes:    routes,
		p:         p,
		src:       &moveSource{region: region},
	}
	shared, err := p.WrapTLSListener(moveRoutableListener{Listener: linkLn, ip: visitorIP}, func(string) bool { return false }, func(string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shared.Close() })
	mesh, err := forward.New(forward.Config{
		NodeID:       id,
		Certificate:  n.link.cert,
		Peers:        n.src,
		Holders:      n.src,
		Held:         n,
		Injector:     shared,
		TCPInjector:  p,
		UDPInjector:  p,
		ByWorkspace:  byWorkspace,
		DialTimeout:  500 * time.Millisecond,
		OpenTimeout:  time.Second,
		PeerInterval: 50 * time.Millisecond,
		SeedInterval: 100 * time.Millisecond,
		HeldInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	n.mesh = mesh
	p.SetForwarding(ForwardHooks{Forwarder: mesh, Mesh: mesh})
	// Serve the mesh's UDP companion listener on the same port as its link listener.
	qln, err := quic.ListenAddr(net.JoinHostPort("127.0.0.1", strconv.Itoa(int(n.linkPort))), mesh.DatagramTLS(), &quic.Config{EnableDatagrams: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = qln.Close() })
	go func() {
		for {
			conn, err := qln.Accept(t.Context())
			if err != nil {
				return
			}
			mesh.AcceptDatagrams(conn)
		}
	}()
	// Accept inbound peer links delivered by WrapTLSListener.
	go func() {
		for {
			conn, err := shared.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	if err := p.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	return n
}

func (n *moveNode) peer(workspaces ...string) nodemesh.Peer {
	return nodemesh.Peer{
		NodeID:     n.id,
		Region:     n.region,
		Host:       "127.0.0.1",
		Port:       n.linkPort,
		SPKISHA256: n.link.pin,
		Workspaces: workspaces,
	}
}

func (n *moveNode) startMesh(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if err := n.mesh.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = n.mesh.Stop(stop)
	})
}

func attachMoveCarrier(t *testing.T, n *moveNode, tcpPort, udpPort uint16, tag string) *testCarrierClient {
	t.Helper()
	carrier, machine := testEdgeLeaseCarrierPair(t, replicaIdentity("host_pinned", "connector_pinned", "session_pinned", 3))
	if err := n.routes.AttachReplica(carrier, "key", "thumb", replicaState(replicaRule(), carrier.Identity().Generation, "assignment_1", "region_01", time.Millisecond, 8)); err != nil {
		t.Fatal(err)
	}
	tcpDec := publicTCPDecision(time.Now().UTC(), tcpPort)
	tcpDec.Binding.Entry = "test"
	tcpDec.Binding.ListenerID = "listener_tcp"
	udpDec := udpDecision(udpPort)
	udpDec.Binding.Entry = "test"
	udpDec.Binding.ListenerID = "listener_udp"
	n.authority.set(tcpDec, udpDec)
	go func() {
		for {
			stream, open, err := machine.AcceptStream(context.Background())
			if err != nil {
				return
			}
			switch open.Kind {
			case "tcp_public":
				go func(s *testCarrierStream) {
					defer s.Close()
					if _, err := connectorprotocol.ReadIngressDecision(s, time.Now().UTC()); err != nil {
						return
					}
					buf := make([]byte, 64)
					nr, err := s.Read(buf)
					if err != nil {
						return
					}
					_, _ = s.Write(append([]byte(tag+":"), buf[:nr]...))
				}(stream)
			case connectorprotocol.UDPPublic:
				var mu sync.Mutex
				var channel *udpflow.Channel
				mu.Lock()
				channel, err = udpflow.Accept(stream, nil, udpflow.IDOf(open.RequestID), func(client netip.AddrPort, payload []byte) {
					mu.Lock()
					defer mu.Unlock()
					channel.Send(client, append([]byte(tag+":"), payload...))
				}, nil)
				mu.Unlock()
				if err != nil {
					_ = stream.Close()
				}
			default:
				_ = stream.Close()
			}
		}
	}()
	return machine
}

func probeTCP(port uint16, payload string, wait time.Duration) string {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), wait)
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(wait))
	if _, err := conn.Write([]byte(payload)); err != nil {
		return ""
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		return ""
	}
	return string(buf[:n])
}

func TestMovedPortStaysReachableByForwarding(t *testing.T) {
	for _, tc := range []struct {
		name        string
		byWorkspace bool
	}{
		{name: "managed", byWorkspace: false},
		{name: "own", byWorkspace: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tcpPort, udpPort uint16
			tcpPort = freePublicPort(t)
			udpPort = freePublicPort(t)
			for udpPort == tcpPort {
				udpPort = freePublicPort(t)
			}
			first := newMoveNode(t, "edge-1", "test", []string{"test"}, net.IPv4(198, 18, 0, 1), tc.byWorkspace)
			second := newMoveNode(t, "edge-2", "r2", []string{"test", "r2"}, net.IPv4(198, 18, 0, 2), tc.byWorkspace)
			var ws []string
			seedWS := ""
			if tc.byWorkspace {
				ws = []string{"w1"}
				seedWS = "w1"
			}
			keys := []string{
				nodemesh.TCPKey(nodemesh.EntryPort{Entry: "test", Port: tcpPort}),
				nodemesh.UDPKey(nodemesh.EntryPort{Entry: "test", Port: udpPort}),
			}
			first.src.peers = []nodemesh.Peer{second.peer(ws...)}
			second.src.peers = []nodemesh.Peer{first.peer(ws...)}
			if tc.byWorkspace {
				first.src.setOwned(seedWS, keys, first.id)
				second.src.setOwned(seedWS, keys, first.id)
			}
			firstMachine := attachMoveCarrier(t, first, tcpPort, udpPort, "first")
			first.startMesh(t)
			second.startMesh(t)
			waitFor(t, "mesh link", func() bool {
				return first.mesh.Stats().Links == 1 && second.mesh.Stats().Links == 1
			})

			udp := udpClient(t, udpPort)
			waitFor(t, "first serves TCP", func() bool { return probeTCP(tcpPort, "ping", 200*time.Millisecond) == "first:ping" })
			waitFor(t, "first serves UDP", func() bool {
				return bytes.Equal(ask(t, udp, []byte("hello"), 200*time.Millisecond), []byte("first:hello"))
			})

			// Move the machine to the edge in region r2.
			moved := time.Now()
			first.authority.set()
			_ = firstMachine.Close()
			attachMoveCarrier(t, second, tcpPort, udpPort, "second")
			if tc.byWorkspace {
				first.src.setOwned(seedWS, keys, second.id)
				second.src.setOwned(seedWS, keys, second.id)
			}

			var tcpDone, udpDone atomic.Bool
			var tcpDown, udpDown time.Duration
			var wg sync.WaitGroup
			deadline := moved.Add(10 * time.Second)
			wg.Go(func() {
				for time.Now().Before(deadline) {
					if probeTCP(tcpPort, "ping", 200*time.Millisecond) == "second:ping" {
						tcpDown = time.Since(moved)
						tcpDone.Store(true)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
			wg.Go(func() {
				for time.Now().Before(deadline) {
					if bytes.Equal(ask(t, udp, []byte("hello"), 200*time.Millisecond), []byte("second:hello")) {
						udpDown = time.Since(moved)
						udpDone.Store(true)
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
			wg.Wait()
			t.Logf("%s: TCP recovery=%v (ok=%t) UDP recovery=%v (ok=%t)", tc.name, tcpDown, tcpDone.Load(), udpDown, udpDone.Load())
			if !tcpDone.Load() || !udpDone.Load() {
				t.Fatalf("%s: port did not keep answering after move: tcp=%t (%v) udp=%t (%v) first.TCPPorts=%v first.UDPPorts=%v",
					tc.name, tcpDone.Load(), tcpDown, udpDone.Load(), udpDown, first.mesh.TCPPorts(), first.mesh.UDPPorts())
			}
		})
	}
}
