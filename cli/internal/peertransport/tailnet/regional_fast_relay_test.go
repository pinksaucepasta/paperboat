package tailnet

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"

	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// answeringRegionalEngine reaches near and answers every control packet there at once, as the peer; no other relay connects.
type answeringRegionalEngine struct {
	failingRegionalEngine
	near      RegionalNode
	recovery  *regionalRecovery
	peer      *regionalControl
	peerKey   key.NodePublic
	clientKey key.NodePublic
}

func (e *answeringRegionalEngine) PrepareRelay(ctx context.Context, id tailcfg.DERPRegionID) error {
	if id == regionalID(e.near.NodeID) {
		return nil
	}
	<-ctx.Done()
	return ctx.Err()
}

func (e *answeringRegionalEngine) SendRelayControl(_ key.NodePublic, id tailcfg.DERPRegionID, packet []byte) error {
	if reply, _ := e.peer.handle(e.clientKey, e.near, 1, packet, func() error { return nil }, "derp_quic"); len(reply) > 0 {
		e.recovery.inbox <- regionalInbound{id, e.peerKey, reply}
	}
	return nil
}

func (e *answeringRegionalEngine) SetPeerRelayRegion(key.NodePublic, tailcfg.DERPRegionID) error {
	return nil
}

// Windows' clock moves in steps, so an answer from a near relay can take no time at all. The sweep that measured it was
// dropped as invalid, and the relay that carried the data was chosen a sweep later or not at all. The bubble's clock
// stands still while the answer travels.
func TestARelayThatAnswersWithinOneClockStepIsSelected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, cfg, signer, _ := networkTestAuthority(t)
		now, remote := time.Now().Unix(), key.NewNode()
		cfg.ExpiresAt, cfg.Peers[0].Scopes[0].ExpiresAt = now+600, now+600
		cfg.Peers[0].Identity = networkTestBinding("machine", "machine_test", "fd7a:115c:a1e0::2", remote)
		if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
			t.Fatal(err)
		}
		var nodes []RegionalNode
		a.relay.grants = map[string]peernetwork.RelayGrant{}
		for _, id := range []string{"relay_away", "relay_near"} {
			nodes = append(nodes, RegionalNode{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", Region: "test", FailureDomain: id, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: id + ".example.test", EndpointQUICPort: 443, State: "ready", ObservedAt: now, ExpiresAt: now + 600, CapacityUsed: 1, CapacityObservedAt: now})
			a.relay.grants[id] = peernetwork.RelayGrant{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", ExpiresAt: now + 600}
		}
		a.regional = &RegionalCandidates{IssuedAt: now, ExpiresAt: now + 600, Nodes: nodes}
		r := a.newRegionalRecoveryLocked()
		r.engine = &answeringRegionalEngine{near: nodes[1], recovery: r, peer: newRegionalControl(remote, time.Now), peerKey: remote.Public(), clientKey: a.private.Public()}
		r.peerID = cfg.Peers[0].Identity.EndpointID
		a.relay.recovery = r
		ctx, cancel := context.WithCancel(t.Context())
		go r.run(ctx)
		defer func() { cancel(); <-r.done }()
		time.Sleep(regionalProbeTimeout) // the relay that does not connect holds the first sweep this long
		synctest.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.status.NodeID != "relay_near" || r.status.Redundancy != RedundancyReduced {
			t.Fatalf("after the first sweep: %+v", r.status)
		}
	})
}
