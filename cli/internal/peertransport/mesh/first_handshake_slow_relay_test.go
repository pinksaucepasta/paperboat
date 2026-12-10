package mesh

import (
	"context"
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// P-15: right after a daemon restart, the first `pb ssh` to the machine itself lost its first QUIC handshake in 54 of
// 60 restarts. The fresh dialer's relay connect took 650 ms, but the 500 ms hold on a new handshake ran from the
// direct answer, so the dial was released before its handshake had left. The host could answer the first initiation
// only through the relay, where the dialer was not connected yet: the answer was lost, and wireguard-go sends the
// next initiation only 5 s later. The hold now runs from when the handshake left, so the first flow gets through.
func TestNewHandshakeOnASlowRelayConnectIsReleasedOnlyAfterItLeft(t *testing.T) {
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	slow := slowRelayRegion(t, region, 650*time.Millisecond)
	dialerKey, hostKey := key.NewNode(), key.NewNode()
	dialerAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::60"), netip.MustParseAddr("fd7a:115c:a1e0::61")
	trace := newFailureTrace(t)
	host := startEchoEngine(t, region, hostKey, hostAddr, dialerKey.Public(), dialerAddr, trace.logf("host"))
	// Not on its relay yet, as a daemon that just started: the handshake's first send connects it.
	dialer := &Server{Key: dialerKey, LocalAddr: dialerAddr, Region: slow, AllowedPeers: map[key.NodePublic]netip.Addr{hostKey.Public(): hostAddr}, Logf: trace.logf("dialer")}
	if err := dialer.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dialer.Close() })
	// The host knows the dialer's disco key but no endpoint of it, so its handshake answers take the relay.
	if err := host.SetPeerContacts(map[key.NodePublic]PeerContact{dialerKey.Public(): {Disco: dialer.lb.discoPublic()}}); err != nil {
		t.Fatal(err)
	}
	if err := dialer.SetPeerContacts(map[key.NodePublic]PeerContact{hostKey.Public(): {Disco: host.lb.discoPublic(), Endpoints: loopbackEndpoints(t, host)}}); err != nil {
		t.Fatal(err)
	}
	// Under QUIC's 1 s handshake timeout: a lost first initiation costs wireguard-go's 5 s retry.
	echoWithin(t, trace, dialer, host, time.Second)
}

// loopbackEndpoints waits for s's local endpoints and returns the loopback and private ones.
func loopbackEndpoints(t *testing.T, s *Server) []netip.AddrPort {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var local []netip.AddrPort
		for _, ep := range s.LocalEndpoints() {
			if ep.Addr().IsLoopback() || ep.Addr().IsPrivate() {
				local = append(local, ep)
			}
		}
		if len(local) > 0 {
			return local[:min(len(local), maxPeerContactEndpoints)]
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the engine found no local endpoint")
	return nil
}

// slowRelayRegion is region reached through a TCP proxy that holds every new connection for delay before it reaches
// the relay, as a relay connect right after a daemon restart.
func slowRelayRegion(t *testing.T, region *tailcfg.DERPRegion, delay time.Duration) *tailcfg.DERPRegion {
	t.Helper()
	node := region.Nodes[0]
	target := net.JoinHostPort(node.IPv4, strconv.Itoa(node.DERPPort))
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() { cancel(); _ = listener.Close() })
	go func() {
		for {
			in, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer in.Close()
				select {
				case <-time.After(delay):
				case <-ctx.Done():
					return
				}
				out, err := (&net.Dialer{}).DialContext(ctx, "tcp", target)
				if err != nil {
					return
				}
				defer out.Close()
				go func() { _, _ = io.Copy(out, in); _ = out.Close() }()
				_, _ = io.Copy(in, out)
			}()
		}
	}()
	copied := *region
	slowNode := *node
	slowNode.DERPPort = listener.Addr().(*net.TCPAddr).Port
	copied.Nodes = []*tailcfg.DERPNode{&slowNode}
	return &copied
}
