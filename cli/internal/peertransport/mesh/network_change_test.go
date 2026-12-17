package mesh

import (
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/wgengine/filter"
)

// movingPackets is a device that changes networks: move takes it off network A, so every socket bound so far goes
// silent in both directions (the old network is gone, nothing errors), and sockets bound afterwards are on network B,
// on another port (another NAT mapping), so the peer has to learn the new endpoint.
type movingPackets struct {
	mu    sync.Mutex
	bound []*atomic.Bool
	moved bool
}

func (m *movingPackets) ListenPacket(ctx context.Context, network, address string) (net.PacketConn, error) {
	drop := new(atomic.Bool)
	m.mu.Lock()
	m.bound = append(m.bound, drop)
	if m.moved {
		if host, _, err := net.SplitHostPort(address); err == nil {
			address = net.JoinHostPort(host, "0")
		}
	}
	m.mu.Unlock()
	return blackholePackets{drop}.ListenPacket(ctx, network, address)
}

func (m *movingPackets) move() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, drop := range m.bound {
		drop.Store(true)
	}
	m.bound, m.moved = nil, true
}

// A phone on a direct path moves from network A to network B (Wi-Fi to mobile data, or to another Wi-Fi). The
// engine's sockets stay bound to A until it is told (Android's monitor polls every 10 minutes): the session limps
// on the relay at best. Once the app reports the change, the sockets are rebound on B (a new port) and the direct
// path is found again within seconds, as tailscale-android does (libtailscale/net.go:248-263, backend.go:301-313).
func TestDirectPathMovesToTheNewNetworkWhenTheAppReportsTheChange(t *testing.T) {
	relay := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	phoneNetwork := &movingPackets{}
	phoneKey, hostKey := key.NewNode(), key.NewNode()
	phoneAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::72"), netip.MustParseAddr("fd7a:115c:a1e0::73")
	echo := func(uint16) func(ConnPacketConn) {
		return func(connection ConnPacketConn) {
			buffer := make([]byte, 2048)
			for {
				n, err := connection.Read(buffer)
				if err != nil {
					return
				}
				_, _ = connection.Write(buffer[:n])
			}
		}
	}
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr, packets interface {
		ListenPacket(context.Context, string, string) (net.PacketConn, error)
	}, serve bool) *Server {
		s := &Server{Key: k, LocalAddr: addr, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr}, TestOnlyPacketListener: packets}
		if serve {
			s.ServedUDPPorts, s.OnUDP = []filter.PortRange{{First: 443, Last: 443}}, echo
		}
		if err := s.SetRelayRegions([]*tailcfg.DERPRegion{relay}); err != nil {
			t.Fatal(err)
		}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := s.PrepareRelay(ctx, relay.RegionID); err != nil {
			t.Fatal(err)
		}
		return s
	}
	host := start(hostKey, hostAddr, phoneKey.Public(), phoneAddr, blackholePackets{new(atomic.Bool)}, true)
	phone := start(phoneKey, phoneAddr, hostKey.Public(), hostAddr, phoneNetwork, false)
	endpoints := func(s *Server) []netip.AddrPort {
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
	if err := host.SetPeerContacts(map[key.NodePublic]PeerContact{phoneKey.Public(): {Disco: phone.lb.discoPublic(), Endpoints: endpoints(phone)}}); err != nil {
		t.Fatal(err)
	}
	if err := phone.SetPeerContacts(map[key.NodePublic]PeerContact{hostKey.Public(): {Disco: host.lb.discoPublic(), Endpoints: endpoints(host)}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	connection, err := phone.DialAuthorizedUDP(ctx, hostKey.Public(), host.lb.discoPublic(), netip.AddrPortFrom(hostAddr, 443))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	var sequence uint64
	ping := func(within time.Duration) bool { // each ping its own payload: a late echo of an earlier one does not count
		sequence++
		payload := binary.BigEndian.AppendUint64(bytes.Repeat([]byte{0x5a}, 504), sequence)
		_ = connection.SetDeadline(time.Now().Add(within))
		if _, err := connection.Write(payload); err != nil {
			return false
		}
		buffer := make([]byte, 2048)
		for {
			n, err := connection.Read(buffer)
			if err != nil {
				return false
			}
			if bytes.Equal(buffer[:n], payload) {
				return true
			}
		}
	}
	direct := func() bool { return phone.PeerPath(hostKey.Public()) == "direct" }
	deadline := time.Now().Add(15 * time.Second)
	for !direct() || !ping(time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("no direct path on network A to start from (path %q)", phone.PeerPath(hostKey.Public()))
		}
		time.Sleep(100 * time.Millisecond)
	}

	phoneNetwork.move()
	// Not told, the engine stays bound to network A: the echo comes back only once it has fallen back to the relay.
	cut := time.Now()
	for !ping(500 * time.Millisecond) {
		if time.Since(cut) > deadlinePathRecovery {
			t.Fatalf("no echo %v after leaving network A (path %q)", time.Since(cut), phone.PeerPath(hostKey.Public()))
		}
	}

	phone.LinkChanged(true)
	told := time.Now()
	for !direct() || !ping(500*time.Millisecond) {
		if time.Since(told) > deadlinePathRecovery {
			t.Fatalf("no direct path on network B %v after the app reported the change (path %q)", time.Since(told), phone.PeerPath(hostKey.Public()))
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("direct on network B %v after the change was reported", time.Since(told))
}
