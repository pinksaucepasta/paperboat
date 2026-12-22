package native_test

import (
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	hostserver "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/nativeprivate"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/udpflow"
	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
)

// udpNetwork is a client and a machine that serves private UDP as an installed one does: the peer's datagrams reach the
// carrier, a loopback stream takes them to the worker, and the worker's sockets to the service.
type udpNetwork struct {
	t       *testing.T
	ctx     context.Context
	client  *native.Owner
	address func(class peerquic.Class) *native.Session
	revoked chan struct{}
	carried atomic.Int64
	streams atomic.Int64
	origins tunnelmanager.UDPOrigins
}

func newUDPNetwork(t *testing.T, relayed bool) *udpNetwork {
	t.Helper()
	t.Setenv("IN_TS_TEST", "true")
	if relayed {
		envknob.SetenvForTest(t, "TS_DEBUG_ALWAYS_USE_DERP", "true")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	signerPublic, signerPrivate, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := testKeys{"native_test": signerPublic}
	clientTLS, clientFingerprint := testTLS(t, "udp-cli")
	serverTLS, serverFingerprint := testTLS(t, "udp-machine")
	clientBinding := tailnet.NetworkBinding{AccountID: "account_udp", EndpointID: "cli_udp", Role: "cli", EndpointGeneration: 1, QUICCertificateFingerprint: clientFingerprint, VirtualAddress: "fd7a:115c:a1e0::91"}
	serverBinding := tailnet.NetworkBinding{AccountID: "account_udp", EndpointID: "machine_udp", Role: "machine", MachineID: "machine_udp", EndpointGeneration: 1, MachineGeneration: 1, QUICCertificateFingerprint: serverFingerprint, VirtualAddress: "fd7a:115c:a1e0::92"}
	clientAuthority, serverAuthority := testAuthority(t, clientBinding, keys), testAuthority(t, serverBinding, keys)
	clientBinding.WireGuardPublicKey, clientBinding.KeyGeneration = prepareBinding(t, clientAuthority)
	serverBinding.WireGuardPublicKey, serverBinding.KeyGeneration = prepareBinding(t, serverAuthority)
	now := time.Now().UTC().Truncate(time.Second)
	clientConfig := testConfiguration(now.Unix(), 1, clientBinding, serverBinding, "dial")
	serverConfig := testConfiguration(now.Unix(), 1, serverBinding, clientBinding, "accept")
	applyTestConfiguration(t, clientAuthority, signerPrivate, clientConfig)
	applyTestConfiguration(t, serverAuthority, signerPrivate, serverConfig)
	var region *tailcfg.DERPRegion
	if relayed {
		relayTLS, _ := testTLS(t, "localhost")
		certificate, err := x509.ParseCertificate(relayTLS.Certificates[0].Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(certificate)
		socket, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		relay, err := derpquic.NewServer(derpquic.Verifier{Issuer: "https://api.example.test", NodeID: "relay_udp", NodeGeneration: 1, ProcessEpoch: "epoch_udp", Keys: map[string]ed25519.PublicKey{"native_test": signerPublic}})
		if err != nil {
			t.Fatal(err)
		}
		relayCtx, stopRelay := context.WithCancel(ctx)
		go func() { _ = relay.Serve(relayCtx, socket, relayTLS) }()
		t.Cleanup(func() { stopRelay(); _ = relay.Close(); relay.Wait(); _ = socket.Close() })
		node := tailnet.RegionalNode{NodeID: "relay_udp", NodeGeneration: 1, ProcessEpoch: "epoch_udp", Region: "test", FailureDomain: "test-a", Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "127.0.0.1", EndpointQUICPort: uint16(socket.LocalAddr().(*net.UDPAddr).Port), State: "ready", ObservedAt: now.Unix(), ExpiresAt: now.Add(2 * time.Minute).Unix(), CapacityUsed: 1, CapacityObservedAt: now.Unix()}
		applyRelayAuthority(t, clientAuthority, signerPrivate, clientConfig, clientTLS, node)
		_ = applyConfiguredRelay(t, clientAuthority, clientTLS, roots, node)
		applyRelayAuthority(t, serverAuthority, signerPrivate, serverConfig, serverTLS, node)
		region = applyConfiguredRelay(t, serverAuthority, serverTLS, roots, node)
	} else {
		region = integration.RunDERPAndSTUN(t, func(string, ...any) {}, "127.0.0.1").Regions[1]
	}
	clientOwner, err := native.NewOwner(native.Config{Authority: clientAuthority, TLS: clientTLS})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientOwner.Close() })
	serverOwner, err := native.NewOwner(native.Config{Authority: serverAuthority, TLS: serverTLS})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverOwner.Close() })
	descriptor, err := serverAuthority.Listen(region)
	if err != nil {
		t.Fatal(err)
	}
	n := &udpNetwork{t: t, ctx: ctx, client: clientOwner, revoked: make(chan struct{})}
	t.Cleanup(func() { n.origins.Keep(nil) })
	go func() { _ = serverOwner.Listen(ctx, region, n.serve) }()
	n.address = func(class peerquic.Class) *native.Session {
		t.Helper()
		session, err := clientOwner.Dial(ctx, descriptor.Address(), "machine_udp", class)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	return n
}

func (n *udpNetwork) serve(ctx context.Context, session *native.Session) error {
	for {
		stream, header, err := session.AcceptAuthorized(ctx, func(context.Context, streamauth.Header) (string, error) { return "grant_test", nil })
		if errors.Is(err, native.ErrStreamRejected) {
			continue
		}
		if err != nil {
			return err
		}
		go func() {
			defer stream.Close()
			if header.Consumer != "private_udp" {
				b := make([]byte, 8)
				for {
					if _, err := stream.Read(b); err != nil {
						return
					}
					if _, err := stream.Write(b); err != nil {
						return
					}
				}
			}
			n.streams.Add(1)
			defer n.streams.Add(-1)
			carrier, worker := loopbackPair(n.t)
			defer carrier.Close()
			go n.work(ctx, header, worker)
			_ = hostserver.BridgeNativePrivateUDP(stream, carrier, session.Datagrams(), udpflow.IDOf(header.StreamID), func(bytes int, _ bool) { n.carried.Add(int64(bytes)) })
		}()
	}
}

func (n *udpNetwork) work(ctx context.Context, header streamauth.Header, worker net.Conn) {
	defer worker.Close()
	_ = hostserver.ServeNativePrivateUDP(ctx, header, worker, nil, func(context.Context, nativeprivate.Binding) (time.Time, <-chan struct{}, error) {
		return time.Now().Add(time.Minute), n.revoked, nil
	}, func(ctx context.Context, binding nativeprivate.Binding, stream net.Conn, mux *udpflow.Mux, id udpflow.ID, _ hostserver.PacketCount) (func() error, error) {
		return func() error {
			return n.origins.ServePrivate(ctx, stream, mux, id, tunnelmanager.PrivateUDP{Key: binding.TargetAddress, Address: netip.MustParseAddrPort(binding.TargetAddress), Dial: func(a netip.AddrPort) (net.Conn, error) { return net.Dial("udp", a.String()) }})
		}, nil
	}, nil)
}

func loopbackPair(t *testing.T) (net.Conn, net.Conn) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Error(err)
		return net.Pipe()
	}
	defer listener.Close()
	dialed := make(chan net.Conn, 1)
	go func() { c, _ := net.Dial("tcp", listener.Addr().String()); dialed <- c }()
	accepted, err := listener.Accept()
	if err != nil {
		t.Error(err)
		return net.Pipe()
	}
	return accepted, <-dialed
}

// open is one viewer's channel to the machine's UDP port at target.
func (n *udpNetwork) open(session *native.Session, target string, handler udpflow.Handler) (*udpflow.Channel, error) {
	n.t.Helper()
	_, port, _ := net.SplitHostPort(target)
	stream := "stream_udp_" + port
	expires := time.Now().UTC().Add(time.Minute)
	binding, _ := json.Marshal(nativeprivate.Binding{UserID: "account_udp", CLIClientSessionID: "session_udp", AccessSessionID: "grant_test", InstallationGeneration: 1, BootID: "boot_udp", PolicyGeneration: 1, AnnouncementGeneration: 1,
		Schema: nativeprivate.SchemaV1, ResourceKind: "machine_service", ResourceID: "machine_udp", ResourceGeneration: 1, RouteID: "udp:" + port, RouteGeneration: 1, TargetGeneration: 1, OwnerEndpointID: "machine_udp", Protocol: "udp", TargetScheme: "udp", TargetAddress: target, ExpiresAt: expires})
	header, err := streamauth.NewNativePrivate("operation_udp", "private_udp", stream, "credential", expires, 1<<40, binding)
	if err != nil {
		return nil, err
	}
	connection, err := session.OpenAuthorized(n.ctx, header, "grant_test", "private_access")
	if err != nil {
		return nil, err
	}
	var ready [1]byte
	if _, err = io.ReadFull(connection, ready[:]); err != nil || ready[0] != 0 {
		return nil, fmt.Errorf("not admitted: %v %w", ready, err)
	}
	return udpflow.Open(connection, session.Datagrams(), udpflow.IDOf(stream), handler, nil)
}

func udpEcho(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.UDPConn).SetReadBuffer(4 << 20)
	t.Cleanup(func() { _ = conn.Close() })
	go func() {
		b := make([]byte, 65536)
		for {
			size, from, err := conn.ReadFrom(b)
			if err != nil {
				return
			}
			_, _ = conn.WriteTo(b[:size], from)
		}
	}()
	return conn.LocalAddr().String()
}

var udpViewer = netip.MustParseAddrPort("127.0.0.1:4000")

// Packets of every size reach the service and return whole, direct and relayed; revoking access ends the running channel.
func TestPrivateUDPOverTheMesh(t *testing.T) {
	for _, relayed := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "relayed"}[relayed], func(t *testing.T) {
			n := newUDPNetwork(t, relayed)
			answers := make(chan int, 64)
			channel, err := n.open(n.address(peerquic.ClassDatagram), udpEcho(t), func(client netip.AddrPort, payload []byte) {
				if client == udpViewer {
					answers <- len(payload)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, size := range []int{0, 1, 512, 1200, 1472, 4096, udpflow.MaxPacket} {
				deadline := time.After(10 * time.Second)
				again := time.NewTicker(300 * time.Millisecond) // a lost packet is the sender's to repeat
				channel.Send(udpViewer, make([]byte, size))
			answer:
				for {
					select {
					case got := <-answers:
						if got == size {
							break answer
						}
					case <-again.C:
						channel.Send(udpViewer, make([]byte, size))
					case <-deadline:
						t.Fatalf("a packet of %d bytes never came back", size)
					}
				}
				again.Stop()
			}
			if n.carried.Load() < 2*(1+512+1200+1472+4096+udpflow.MaxPacket) {
				t.Fatalf("%d bytes metered", n.carried.Load())
			}
			close(n.revoked)
			select {
			case <-channel.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("the channel outlived its access")
			}
		})
	}
}

// A machine's interactive association refuses UDP channels rather than carrying them beside terminals.
func TestPrivateUDPNeedsItsOwnAssociation(t *testing.T) {
	n := newUDPNetwork(t, false)
	if mux := n.address(peerquic.ClassInteractive).Datagrams(); mux != nil {
		t.Fatal("the interactive association carries datagrams")
	}
}

// A flood on one UDP port slows neither a terminal nor another UDP port's flow by more than a machine's own noise.
func TestPrivateUDPFloodLeavesOthersAlone(t *testing.T) {
	n := newUDPNetwork(t, false)
	terminal := openFairnessStream(t, n.ctx, n.address(peerquic.ClassInteractive), "terminal", "terminal")
	defer terminal.Close()
	idleP95, idleMaximum := fairnessSummary(sampleFairness(t, terminal, fairnessSamples))

	session := n.address(peerquic.ClassDatagram)
	flood, err := n.open(session, udpEcho(t), func(netip.AddrPort, []byte) {})
	if err != nil {
		t.Fatal(err)
	}
	other := newUDPProbe()
	game, err := n.open(session, udpEcho(t), other.receive)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var floods sync.WaitGroup
	for i := range 4 {
		floods.Go(func() {
			payload := make([]byte, 1200)
			for sent := 0; ; sent++ {
				select {
				case <-stop:
					return
				default:
					flood.Send(netip.AddrPortFrom(udpViewer.Addr(), uint16(5000+i)), payload)
				}
				if sent%64 == 0 {
					time.Sleep(time.Millisecond) // about 2.4 Gbit/s offered
				}
			}
		})
	}
	defer func() { close(stop); floods.Wait() }()
	for range 200 {
		other.send(64, func(b []byte) { game.Send(udpViewer, b) })
		time.Sleep(10 * time.Millisecond)
	}
	var phases [fairnessPhases][]time.Duration
	for phase := range phases {
		phases[phase] = sampleFairness(t, terminal, fairnessSamples)
	}
	assertFairness(t, "terminal beside a UDP flood", phases, idleP95, idleMaximum)
	time.Sleep(500 * time.Millisecond)
	result := other.result()
	t.Logf("another UDP port beside the flood: %s", result)
	if result.received < 160 {
		t.Errorf("another UDP port lost %d of 200 packets to a flood on the first", 200-result.received)
	}
}

// udpProbe numbers and times packets that come back.
type udpProbe struct {
	mu    sync.Mutex
	start time.Time
	sent  uint64
	times []time.Duration
	bytes int64
	last  time.Duration
}

func newUDPProbe() *udpProbe { return &udpProbe{start: time.Now()} }

func (p *udpProbe) send(size int, send func([]byte)) {
	b := make([]byte, size)
	p.mu.Lock()
	p.sent++
	p.mu.Unlock()
	binary.BigEndian.PutUint64(b, uint64(time.Since(p.start)))
	send(b)
}

func (p *udpProbe) receive(_ netip.AddrPort, payload []byte) {
	if len(payload) < 8 {
		return
	}
	now := time.Since(p.start)
	p.mu.Lock()
	p.times = append(p.times, now-time.Duration(binary.BigEndian.Uint64(payload)))
	p.bytes += int64(len(payload))
	p.last = now
	p.mu.Unlock()
}

type udpResult struct {
	sent, received int
	mbits          float64
	p50, p95       time.Duration
}

func (r udpResult) String() string {
	return fmt.Sprintf("%7.1f Mbit/s back, %5.2f%% lost, round trip p50 %s p95 %s (%d packets)", r.mbits, 100*(1-float64(r.received)/float64(max(r.sent, 1))), r.p50.Round(time.Microsecond), r.p95.Round(time.Microsecond), r.sent)
}

func (p *udpProbe) result() udpResult {
	p.mu.Lock()
	defer p.mu.Unlock()
	r := udpResult{sent: int(p.sent), received: len(p.times)}
	if len(p.times) > 0 {
		slices.Sort(p.times)
		r.p50, r.p95 = p.times[len(p.times)/2], p.times[len(p.times)*95/100]
		r.mbits = float64(p.bytes) * 8 / 1e6 / p.last.Seconds()
	}
	return r
}

// TestMeasurePrivateUDP prints what private UDP carries against plain UDP on this host, both ways at once:
// PAPERBOAT_MEASURE_UDP=<seconds per rate>.
func TestMeasurePrivateUDP(t *testing.T) {
	seconds, _ := strconv.Atoi(os.Getenv("PAPERBOAT_MEASURE_UDP"))
	if seconds < 1 {
		t.Skip("set PAPERBOAT_MEASURE_UDP to the seconds per rate")
	}
	measure := func(name string, open func(udpflow.Handler) func([]byte)) {
		for _, mbits := range []int{1, 50, 100, 200, 400, 800} {
			probe := newUDPProbe()
			send := open(probe.receive)
			probe.send(1200, send) // sockets and paths open with the first packet
			time.Sleep(300 * time.Millisecond)
			probe.mu.Lock()
			probe.sent, probe.times, probe.bytes, probe.start = 0, nil, 0, time.Now()
			probe.mu.Unlock()
			perSecond := float64(mbits) * 1e6 / 8 / 1200
			for {
				due := time.Since(probe.start)
				if due > time.Duration(seconds)*time.Second {
					break
				}
				for float64(probe.sent) < due.Seconds()*perSecond {
					probe.send(1200, send)
				}
				time.Sleep(200 * time.Microsecond)
			}
			time.Sleep(500 * time.Millisecond)
			t.Logf("%-8s %4d Mbit/s sent: %s", name, mbits, probe.result())
		}
	}
	measure("plain", func(handler udpflow.Handler) func([]byte) {
		conn, err := net.Dial("udp", udpEcho(t))
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.(*net.UDPConn).SetReadBuffer(4 << 20)
		t.Cleanup(func() { _ = conn.Close() })
		go func() {
			b := make([]byte, 2048)
			for {
				size, err := conn.Read(b)
				if err != nil {
					return
				}
				handler(udpViewer, b[:size])
			}
		}()
		return func(b []byte) { _, _ = conn.Write(b) }
	})
	for _, relayed := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "relayed"}[relayed], func(t *testing.T) {
			n := newUDPNetwork(t, relayed)
			session := n.address(peerquic.ClassDatagram)
			measure(t.Name()[len("TestMeasurePrivateUDP/"):], func(handler udpflow.Handler) func([]byte) {
				channel, err := n.open(session, udpEcho(t), handler)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = channel.Close() })
				return func(b []byte) { channel.Send(udpViewer, b) }
			})
		})
	}
}
