package mesh

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/tailscale/wireguard-go/device"
	"tailscale.com/envknob"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/key"
	"tailscale.com/types/logger"
)

// A failed dial used to remove the peer from the dialing engine (InvalidateAuthorizedPeer): discovery, the learned path
// and the WireGuard session were rebuilt for every retry, and on a loaded Mac none of the retries converged within 15 s
// (P-15). RestartUnansweredHandshake keeps the peer and an established session, and drops only a handshake the peer has
// not answered, so the next flow starts a new one at once instead of after wireguard-go's 5 s RekeyTimeout.
func TestFailedDialKeepsThePeerAndRestartsOnlyAnUnansweredHandshake(t *testing.T) {
	envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "true")
	t.Cleanup(func() { envknob.Setenv("TS_DEBUG_ALWAYS_USE_DERP", "") })
	region := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1").Regions[1]
	clientKey, hostKey := key.NewNode(), key.NewNode()
	clientAddr := netip.MustParseAddr("fd7a:115c:a1e0::60")
	hostAddr := netip.MustParseAddr("fd7a:115c:a1e0::61")
	trace := newFailureTrace(t)
	client := startEchoEngine(t, region, clientKey, clientAddr, hostKey.Public(), hostAddr, trace.logf("client"))
	host := startEchoEngine(t, region, hostKey, hostAddr, clientKey.Public(), clientAddr, trace.logf("host"))
	peer := host.Key.Public()
	waitState := func(want device.PeerSessionState) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); client.lb.sessionState(peer) != want; time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("client session state %d, want %d", client.lb.sessionState(peer), want)
			}
		}
	}
	peerKept := func() {
		t.Helper()
		client.lb.mu.Lock()
		defer client.lb.mu.Unlock()
		if client.lb.clients[peer] == nil {
			t.Fatal("a failed dial removed the peer and its learned path")
		}
	}

	// The host's WireGuard refuses the client (its peer config is withheld, as during a reset): the client's
	// initiation goes unanswered while the relay handshake and discovery succeed.
	host.lb.mu.Lock()
	host.lb.resetting = clientKey.Public()
	host.lb.mu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	c, err := client.DialAuthorizedUDP(ctx, peer, host.lb.discoPublic(), netip.AddrPortFrom(hostAddr, 443))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	waitState(device.PeerSessionHandshake)
	// The host's handshake worker looks the peer up some milliseconds after the packet arrives. Lifting the refusal
	// or restarting the client before it did let the host answer a handshake the client had dropped, and the
	// client's next initiation then fell inside wireguard-go's 20 ms flood limit: 5 s until the next one (macOS CI).
	for deadline := time.Now().Add(5 * time.Second); !trace.seen("host wg: [v2] Received invalid initiation message"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the host never refused the client's initiation")
		}
	}
	_ = c.Close()
	client.RestartUnansweredHandshake(peer)
	waitState(device.PeerSessionNone)
	peerKept()
	host.lb.mu.Lock()
	host.lb.resetting = key.NodePublic{}
	host.lb.mu.Unlock()
	// The retry's first packet starts a new initiation: well under the 5 s RekeyTimeout the old one would wait.
	echoWithin(t, trace, client, host, 2*time.Second)
	waitState(device.PeerSessionEstablished)

	// A failure on an established session (a slow QUIC handshake) keeps it: the next flow uses it as it is.
	client.RestartUnansweredHandshake(peer)
	time.Sleep(100 * time.Millisecond)
	if state := client.lb.sessionState(peer); state != device.PeerSessionEstablished {
		t.Fatalf("a failed dial dropped the established session (state %d)", state)
	}
	peerKept()
	echoWithin(t, trace, client, host, time.Second)
}
