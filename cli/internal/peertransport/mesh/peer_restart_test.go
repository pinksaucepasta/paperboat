package mesh

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"testing"
	"time"

	"tailscale.com/envknob"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
	"tailscale.com/wgengine/filter"
)

func TestPeerRestartWithSameIdentityReplacesItsPath(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testRestartedPeerPath(t, nil) })
	t.Run("relay", func(t *testing.T) {
		envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
		t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
		regions := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
		testRestartedPeerPath(t, regions.Regions[1])
	})
}

func testRestartedPeerPath(t *testing.T, region *tailcfg.DERPRegion) {
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::30")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::31")
	relayContacts := make(map[*Server][]netip.AddrPort)
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		s := &Server{Key: k, LocalAddr: addr, Region: region, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr},
			ServedUDPPorts: []filter.PortRange{{First: 443, Last: 443}}, OnUDP: func(uint16) func(ConnPacketConn) {
				return func(c ConnPacketConn) {
					defer c.Close()
					var buffer [64]byte
					for {
						n, err := c.Read(buffer[:])
						if err != nil {
							return
						}
						if _, err := c.Write(buffer[:n]); err != nil {
							return
						}
					}
				}
			}}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if region != nil {
			// UDP is disabled: model changed signed candidates while real traffic uses DERP.
			relayContacts[s] = []netip.AddrPort{netip.AddrPortFrom(netip.MustParseAddr("192.0.2.10"), uint16(40000+len(relayContacts)))}
		}
		return s
	}
	endpoints := func(s *Server) []netip.AddrPort {
		if region != nil {
			return relayContacts[s]
		}
		return restartPeerEndpoints(t, s)
	}
	client := start(clientKey, clientAddr, hostKey.Public(), hostAddr)
	host := start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	contacts := func(to, from *Server) {
		t.Helper()
		contact := PeerContact{Disco: from.lb.discoPublic(), Endpoints: endpoints(from)}
		if err := to.SetPeerContacts(map[key.NodePublic]PeerContact{from.Key.Public(): contact}); err != nil {
			t.Fatal(err)
		}
	}
	contacts(client, host)
	contacts(host, client)
	restartExchange(t, client, host)
	restartExchange(t, host, client)
	previous := endpoints(host)
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if err := client.SetPeerContacts(nil); err != nil {
		t.Fatal(err)
	}
	if region == nil {
		holdUDPPorts(t, previous)
	}
	host = start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	if slices.Equal(previous, endpoints(host)) {
		t.Fatal("fixture reused the prior listener endpoints")
	}
	contacts(host, client)
	contacts(client, host)
	restartExchange(t, client, host)
	restartExchange(t, host, client)
	previous = endpoints(client)
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	if region == nil {
		holdUDPPorts(t, previous)
	}
	client = start(clientKey, clientAddr, hostKey.Public(), hostAddr)
	if slices.Equal(previous, endpoints(client)) {
		t.Fatal("fixture reused the prior listener endpoints")
	}
	contacts(client, host)
	contacts(host, client)
	restartExchange(t, host, client)
	restartExchange(t, client, host)
}

// holdUDPPorts keeps a closed listener's ports bound until the test ends, so its replacement cannot be given
// one of them again.
func holdUDPPorts(t *testing.T, endpoints []netip.AddrPort) {
	t.Helper()
	held := map[string]bool{}
	for _, ep := range endpoints {
		network := "udp4"
		if ep.Addr().Is6() {
			network = "udp6"
		}
		key := fmt.Sprint(network, ep.Port())
		if held[key] {
			continue
		}
		held[key] = true
		conn, err := net.ListenUDP(network, &net.UDPAddr{Port: int(ep.Port())})
		if err != nil {
			t.Fatalf("holding the prior listener port: %v", err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
}

func restartExchange(t *testing.T, from, to *Server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	c, err := from.DialAuthorizedUDP(ctx, to.Key.Public(), to.lb.discoPublic(), netip.AddrPortFrom(to.Addr(), 443))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	// One UDP datagram can be lost: with no relay a restarted peer drops its reply until it trusts a path
	// (magicsock endpoint.send). So resend every second until the deadline, as a real transport does.
	deadline, _ := ctx.Deadline()
	var body [7]byte
	for {
		next := time.Now().Add(time.Second)
		if next.After(deadline) {
			next = deadline
		}
		_ = c.SetDeadline(next)
		if _, err = c.Write([]byte("restart")); err == nil {
			_, err = io.ReadFull(c, body[:])
		}
		if err == nil && string(body[:]) == "restart" {
			return
		}
		var late net.Error
		if !errors.As(err, &late) || !late.Timeout() || !time.Now().Before(deadline) {
			t.Fatalf("same-identity carrier unreachable after listener replacement: %q, %v", body, err)
		}
	}
}

func restartPeerEndpoints(t *testing.T, s *Server) []netip.AddrPort {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var endpoints []netip.AddrPort
		for _, ep := range s.LocalEndpoints() {
			if ep.Addr().IsLoopback() || ep.Addr().IsPrivate() {
				endpoints = append(endpoints, ep)
			}
		}
		if len(endpoints) != 0 {
			return endpoints[:min(len(endpoints), maxPeerContactEndpoints)]
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("fixture has no local listener endpoints")
	return nil
}

// A host answers a restarted client on the client's new direct path. forgetPeerPath gave magicsock a new endpoint for
// the client while the WireGuard peer kept the old one, which only knew the addresses from before the restart: every
// answer then crossed the relay for good, and an Unlimited transfer to that host never found an eligible path
// (canary-eu to canary-us, 2026-12-22).
func TestHostAnswersARestartedClientDirectly(t *testing.T) {
	relay := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::32"), netip.MustParseAddr("fd7a:115c:a1e0::33")
	start := func(k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		s := &Server{Key: k, LocalAddr: addr, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr},
			ServedUDPPorts: []filter.PortRange{{First: 443, Last: 443}}, OnUDP: func(uint16) func(ConnPacketConn) {
				return func(c ConnPacketConn) {
					defer c.Close()
					_, _ = io.Copy(c, c)
				}
			}}
		if err := s.SetRelayRegions([]*tailcfg.DERPRegion{relay}); err != nil {
			t.Fatal(err)
		}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	host := start(hostKey, hostAddr, clientKey.Public(), clientAddr)
	hostContact := PeerContact{Disco: host.lb.discoPublic(), Endpoints: restartPeerEndpoints(t, host)}
	connect := func() (*Server, []netip.AddrPort) {
		t.Helper()
		client := start(clientKey, clientAddr, hostKey.Public(), hostAddr)
		endpoints := restartPeerEndpoints(t, client)
		if err := client.SetPeerContacts(map[key.NodePublic]PeerContact{hostKey.Public(): hostContact}); err != nil {
			t.Fatal(err)
		}
		if err := host.SetPeerContacts(map[key.NodePublic]PeerContact{clientKey.Public(): {Disco: client.lb.discoPublic(), Endpoints: endpoints}}); err != nil {
			t.Fatal(err)
		}
		// Exchange before the first look: the host trusts the dead client's path for 6.5 s after it closed.
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(200 * time.Millisecond) {
			restartExchange(t, client, host)
			if host.PeerPath(clientKey.Public()) == "direct" {
				return client, endpoints
			}
			if time.Now().After(deadline) {
				t.Fatalf("the host still answers its client on path %q\n%s", host.PeerPath(clientKey.Public()), host.DebugPeerPath(clientKey.Public()))
			}
		}
	}
	client, previous := connect()
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	holdUDPPorts(t, previous)
	connect()
}
