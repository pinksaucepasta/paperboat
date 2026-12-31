package mesh

import (
	"context"
	"net/netip"
	"testing"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=upstream-engine-behavior
	"tailscale.com/wgengine/filter"
)

// Two workers of one machine live, as during an update. A new dial's question goes to the newer one, and its answer took the WireGuard
// session and the addresses away from the older one: every stream open on it hung for good. The newer one says that the older lives,
// and the open flow and the new dial stay there. Once the older worker is gone, the next answer moves the machine at once.
func TestAnotherWorkersAnswerDoesNotTakeASessionInUse(t *testing.T) {
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr, hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::76"), netip.MustParseAddr("fd7a:115c:a1e0::77")
	host := hostKey.Public()
	start := func(name string, k key.NodePrivate, addr netip.Addr, peer key.NodePublic, peerAddr netip.Addr) *Server {
		t.Helper()
		s := &Server{Key: k, LocalAddr: addr, AllowedPeers: map[key.NodePublic]netip.Addr{peer: peerAddr},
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
			}}
		if err := s.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	contact := func(to, from *Server) {
		t.Helper()
		c := PeerContact{Disco: from.lb.discoPublic(), Endpoints: restartPeerEndpoints(t, from)}
		if err := to.SetPeerContacts(map[key.NodePublic]PeerContact{from.Key.Public(): c}); err != nil {
			t.Fatal(err)
		}
	}
	client := start("client", clientKey, clientAddr, host, hostAddr)
	disco := discoPrivateForNode(hostKey).Public()
	// dial opens a flow whose question to the machine is answered by the worker with this start id, which says whether the other one lives.
	dial := func(start [meowNonceLen]byte, lives bool) ConnPacketConn {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		client.peerReadyMu.Lock()
		var before [2][meowNonceLen]byte
		if w := client.peerReady[host]; w != nil {
			before = [2][meowNonceLen]byte{w.nonce, w.probe}
		}
		client.peerReadyMu.Unlock()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			for ctx.Err() == nil {
				client.peerReadyMu.Lock()
				var asked [meowNonceLen]byte
				if w := client.peerReady[host]; w != nil && w.probe != before[1] {
					asked = w.probe
				} else if w != nil && w.nonce != before[0] {
					asked = w.nonce
				}
				keep := client.peerStarts[host]
				client.peerReadyMu.Unlock()
				if asked != [meowNonceLen]byte{} {
					client.meowed(host, 1, meowed{nonce: asked, start: start, to: client.startID, keep: keep, lives: lives})
					return
				}
				time.Sleep(time.Millisecond)
			}
		}()
		c, err := client.DialAuthorizedUDP(ctx, host, disco, netip.AddrPortFrom(hostAddr, 443))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		<-answered
		return c
	}
	answeredBy := func(c ConnPacketConn, want string, limit time.Duration) {
		t.Helper()
		var buffer [64]byte
		for deadline := time.Now().Add(limit); ; {
			_ = c.SetDeadline(time.Now().Add(200 * time.Millisecond))
			if _, err := c.Write([]byte("who")); err == nil {
				if n, err := c.Read(buffer[:]); err == nil {
					if got := string(buffer[:n]); got != want {
						t.Fatalf("%q answered, want %q", got, want)
					}
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q did not answer within %s", want, limit)
			}
		}
	}

	old := start("old", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(client, old)
	contact(old, client)
	flow := dial(old.startID, false)
	answeredBy(flow, "old", 12*time.Second)

	next := start("next", hostKey, hostAddr, clientKey.Public(), clientAddr)
	contact(next, client)
	contact(client, next)
	for range 3 { // the first question is a whole handshake or a probe, the later ones probes
		opened := dial(next.startID, true)
		answeredBy(flow, "old", 2*time.Second)
		answeredBy(opened, "old", 2*time.Second)
	}
	for range 8 { // past the 6.5 s a direct path is trusted for without an answer
		answeredBy(flow, "old", 2*time.Second)
		time.Sleep(time.Second)
	}

	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	answeredBy(dial(next.startID, false), "next", 3*time.Second)
}
