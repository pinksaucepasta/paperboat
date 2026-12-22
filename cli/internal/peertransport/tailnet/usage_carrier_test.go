package tailnet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/relay/derpquic"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting-test
	"tailscale.com/derp"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting-test
	"tailscale.com/types/key"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting-test
	"tailscale.com/tailcfg"
	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=peer-path-accounting-test
	"tailscale.com/wgengine/magicsock"
)

type usageFakeCarrier struct {
	magicsock.DERPCarrier
	err          error
	packet       derp.ReceivedPacket
	controlCalls int
}

func (*usageFakeCarrier) Transport() string { return "derp_wss" }

func (f *usageFakeCarrier) Send(key.NodePublic, []byte) error              { return f.err }
func (f *usageFakeCarrier) SendControl(key.NodePublic, []byte) error       { f.controlCalls++; return f.err }
func (f *usageFakeCarrier) RecvDetail() (derp.ReceivedMessage, int, error) { return f.packet, 7, f.err }
func TestUsageCarrierActualNodeAndDirection(t *testing.T) {
	peer := key.NewNode().Public()
	node := RegionalNode{NodeID: "actual-reverse-route", NodeGeneration: 2, ProcessEpoch: "boot"}
	r := relayAuthority{usagePeers: map[key.NodePublic]*relayUsageObservation{peer: {}}, nodes: map[tailcfg.DERPRegionID]RegionalNode{regionalID(node.NodeID): node}, grants: map[string]peernetwork.RelayGrant{node.NodeID: {NodeID: node.NodeID, NodeGeneration: 2, ProcessEpoch: "boot", ExpiresAt: time.Now().Add(time.Minute).Unix()}}}
	data := []byte{4, 0, 0, 0, 1}
	fake := &usageFakeCarrier{packet: derp.ReceivedPacket{Source: peer, Data: data}}
	c := &usageObservedCarrier{DERPCarrier: fake, authority: &r, node: node}
	if c.Transport() != "derp_wss" {
		t.Fatal("carrier transport diagnostics lost")
	}
	if err := c.Send(peer, data); err != nil {
		t.Fatal(err)
	}
	if got := r.usageNode(peer, time.Now()); got != "" {
		t.Fatal("one direction named the node of both")
	}
	if _, generation, err := c.RecvDetail(); err != nil || generation != 7 {
		t.Fatal("receive contract changed")
	}
	if got := r.usageNode(peer, time.Now()); got != node.NodeID {
		t.Fatalf("bidirectional actual node = %q", got)
	}
	if got := r.usageNode(peer, time.Now().Add(2*time.Second)); got != "" {
		t.Fatal("stale observation accepted")
	}
	c.record(peer, true, len(data), time.Now())
	r.usagePeers[peer].receive.node.NodeID = "another-node"
	if got := r.usageNode(peer, time.Now()); got != "" {
		t.Fatal("asymmetric relay paths guessed")
	}
	r.usagePeers[peer].send = relayUsageSample{}
	fake.err = errors.New("send failed")
	_ = c.Send(peer, data)
	if got := r.usageNode(peer, time.Now()); got != "" {
		t.Fatal("failed send recorded")
	}
	fake.err = nil
	_ = c.SendControl(peer, data)
	if fake.controlCalls != 1 || !r.usagePeers[peer].send.at.IsZero() {
		t.Fatal("control packet counted or dispatch lost")
	}
	_ = c.Send(peer, []byte("discovery"))
	_ = c.Send(key.NewNode().Public(), data)
	if len(r.usagePeers) != 1 || !r.usagePeers[peer].send.at.IsZero() {
		t.Fatal("unadmitted/discovery packet recorded")
	}
	c.record(peer, false, len(data), time.Now())
	c.record(peer, true, len(data), time.Now())
	if got := r.usageNode(peer, time.Now()); got != node.NodeID {
		t.Fatalf("node after both directions = %q", got)
	}
	grant := r.grants[node.NodeID]
	grant.NodeGeneration++
	r.grants[node.NodeID] = grant
	if got := r.usageNode(peer, time.Now()); got != "" {
		t.Fatal("stale generation recorded")
	}
}

// A stream's bytes are the relay's for what the carriers carried in that direction, and direct for the rest: a peer that
// was only ever relayed, one that moves to a direct path and back, and one relayed over two nodes.
func TestPeerCarriageClaimsWhatRelaysCarried(t *testing.T) {
	a, cfg, signer, _ := networkTestAuthority(t)
	id := cfg.Peers[0].Identity.EndpointID
	if got := a.PeerCarriage(id).Relayed(true, 10); len(got) != 0 {
		t.Fatalf("an unconfigured authority relayed %v", got)
	}
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	peer, err := publicKey(cfg.Peers[0].Identity.WireGuardPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	carriage := a.PeerCarriage(id)
	if _, relayed := carriage.LastRelay(); relayed {
		t.Fatal("a peer nothing was relayed for is on a relay")
	}
	one := &usageObservedCarrier{authority: &a.relay, node: RegionalNode{NodeID: "relay_1"}}
	two := &usageObservedCarrier{authority: &a.relay, node: RegionalNode{NodeID: "relay_2"}}
	claim := func(upload bool, n int64, want map[string]int64) {
		t.Helper()
		if got := carriage.Relayed(upload, n); !maps.Equal(got, want) {
			t.Fatalf("of %d bytes (upload %v) relays carried %v, want %v", n, upload, got, want)
		}
	}
	now := time.Now()
	one.record(peer, true, relayedOverhead+1000, now) // the first bytes of a session
	one.record(peer, true, relayedOverhead-2, now)    // a keepalive carries nothing
	claim(false, 400, map[string]int64{})
	claim(true, 400, map[string]int64{"relay_1": 400})
	claim(true, 5000, map[string]int64{"relay_1": 600}) // the path became direct after 600 more
	claim(true, 5000, map[string]int64{})
	if node, relayed := carriage.LastRelay(); !relayed || node != "relay_1" {
		t.Fatalf("last relay %q %v", node, relayed)
	}
	// A configuration refresh keeps the peer's record, and the path falls back to another relay.
	a.mu.Lock()
	a.relay.mu.Lock()
	a.relay.updateUsagePeersLocked(a.installedPeersLocked())
	a.relay.mu.Unlock()
	a.mu.Unlock()
	two.record(peer, false, relayedOverhead+700, now.Add(-2*relayUsageFreshness))
	claim(false, 1000, map[string]int64{"relay_2": 700})
	a.relay.mu.Lock()
	a.relay.usagePeers[peer].receive.at = now.Add(-2 * relayUsageFreshness)
	a.relay.mu.Unlock()
	if node, relayed := carriage.LastRelay(); relayed {
		t.Fatalf("a peer whose relayed data stopped is still on %q", node)
	}
}

func (*usageFakeCarrier) Close() error { return nil }

func TestCarrierFailureWakesRecoveryButIdleReapDoesNot(t *testing.T) {
	for _, closed := range []bool{false, true} {
		t.Run(fmt.Sprint("closed=", closed), func(t *testing.T) {
			r := &regionalRecovery{grantWake: make(chan struct{}, 1)}
			c := &usageObservedCarrier{DERPCarrier: &usageFakeCarrier{err: io.EOF}, authority: &relayAuthority{recovery: r}}
			if closed {
				_ = c.Close()
			}
			_, _, _ = c.RecvDetail()
			if got := r.repair.Load(); got != !closed {
				t.Fatalf("repair=%v, closed=%v", got, closed)
			}
			want := 1
			if closed {
				want = 0
			}
			if got := len(r.grantWake); got != want {
				t.Fatalf("wakes=%d, closed=%v", got, closed)
			}
		})
	}
}

// magicsock stops a region's reader for good on a fatal error and then refuses to prepare it again; a relay refusal
// read from a carrier reaches it as retryable, and wakes recovery, so a later grant can reconnect the region.
func TestRelayRefusalOnReadIsNotTerminalForMagicsock(t *testing.T) {
	r := &regionalRecovery{grantWake: make(chan struct{}, 1)}
	c := &usageObservedCarrier{DERPCarrier: &usageFakeCarrier{err: derpquic.ErrAdmission}, authority: &relayAuthority{recovery: r}}
	_, _, err := c.RecvDetail()
	var fatal interface{ Fatal() bool }
	if err == nil || errors.As(err, &fatal) && fatal.Fatal() || !r.repair.Load() {
		t.Fatalf("read refusal err=%v repair=%v", err, r.repair.Load())
	}
}

func TestRelayErrorKindNamesTheRejectionCodeNotTheText(t *testing.T) {
	if got := relayErrorKind(fmt.Errorf("dial: %w", derpquic.ErrAdmission)); got != "relay_code_1" {
		t.Fatalf("kind=%q", got)
	}
	if got := relayErrorKind(errors.New("secret detail")); got != "*errors.errorString" {
		t.Fatalf("kind=%q", got)
	}
}

type connectFailingCarrier struct{ usageFakeCarrier }

func (f *connectFailingCarrier) Connect(context.Context) error { return f.err }

func TestRejectedRelayGrantAsksForFreshAuthority(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{fmt.Errorf("dial: %w", derpquic.ErrExpired), 1},
		{derpquic.ErrAdmission, 1},
		{fmt.Errorf("dial: %w", ErrRelayGrantExpired), 0}, // relayCredential already asked on its own backoff
		{io.EOF, 0},
	} {
		refreshes := 0
		dial := &connectFailingCarrier{usageFakeCarrier{err: tc.err}}
		c := &usageObservedCarrier{DERPCarrier: dial, authority: &relayAuthority{}, refresh: func() { refreshes++ }}
		_ = c.Connect(t.Context())
		read := &usageObservedCarrier{DERPCarrier: &usageFakeCarrier{err: tc.err}, authority: &relayAuthority{}, refresh: func() { refreshes++ }}
		_, _, _ = read.RecvDetail()
		if refreshes != 2*tc.want {
			t.Errorf("%v: %d renewal requests from a failed dial and a refused read, want %d", tc.err, refreshes, 2*tc.want)
		}
	}
}
