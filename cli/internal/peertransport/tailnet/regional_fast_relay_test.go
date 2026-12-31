package tailnet

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"

	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

// answeringRegionalEngine connects to the relays in answers and answers every control packet there as the peer, after the
// delay given for the relay; no other relay connects.
type answeringRegionalEngine struct {
	failingRegionalEngine
	mu        sync.Mutex
	answers   map[string]time.Duration
	loseFirst string    // after every second pause the first packet to this relay is lost
	lastSent  time.Time // to loseFirst
	pauses    int
	nodes     []RegionalNode
	recovery  *regionalRecovery
	peer      *regionalControl
	peerKey   key.NodePublic
	clientKey key.NodePublic
}

func (e *answeringRegionalEngine) answering(id tailcfg.DERPRegionID) (RegionalNode, time.Duration, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, n := range e.nodes {
		if delay, ok := e.answers[n.NodeID]; ok && regionalID(n.NodeID) == id {
			return n, delay, true
		}
	}
	return RegionalNode{}, 0, false
}

func (e *answeringRegionalEngine) set(id string, up bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if delete(e.answers, id); up {
		e.answers[id] = 10 * time.Millisecond
	}
}

func (e *answeringRegionalEngine) lost(id tailcfg.DERPRegionID) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.loseFirst == "" || regionalID(e.loseFirst) != id {
		return false
	}
	first := time.Since(e.lastSent) > time.Second
	e.lastSent = time.Now()
	if first {
		e.pauses++
	}
	return first && e.pauses%2 == 0
}

// breakConnection is what magicsock's reader does when the connection to a relay ends.
func (e *answeringRegionalEngine) breakConnection(id string) {
	(&usageObservedCarrier{authority: &e.recovery.authority.relay, node: RegionalNode{NodeID: id}}).lostPath()
}

func (e *answeringRegionalEngine) PrepareRelay(ctx context.Context, id tailcfg.DERPRegionID) error {
	for {
		if _, _, ok := e.answering(id); ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (e *answeringRegionalEngine) SendRelayControl(_ key.NodePublic, id tailcfg.DERPRegionID, packet []byte) error {
	node, delay, ok := e.answering(id)
	if !ok || e.lost(id) {
		return nil
	}
	reply, _ := e.peer.handle(e.clientKey, node, 1, packet, func() error { return nil }, "derp_quic")
	if len(reply) == 0 {
		return nil
	}
	deliver := func() { e.recovery.inbox <- regionalInbound{id, e.peerKey, reply} }
	if delay == 0 {
		deliver()
	} else {
		time.AfterFunc(delay, deliver)
	}
	return nil
}

func (e *answeringRegionalEngine) SetPeerRelayRegion(key.NodePublic, tailcfg.DERPRegionID) error {
	return nil
}

// startAnsweringRecovery runs the recovery loop of a machine paired with one peer over the relays ids, each in its own region.
func startAnsweringRecovery(t *testing.T, ids []string, answers map[string]time.Duration) (*regionalRecovery, *answeringRegionalEngine) {
	t.Helper()
	a, cfg, signer, _ := networkTestAuthority(t)
	now, remote := time.Now().Unix(), key.NewNode()
	cfg.ExpiresAt, cfg.Peers[0].Scopes[0].ExpiresAt = now+600, now+600
	cfg.Peers[0].Identity = networkTestBinding("machine", "machine_test", "fd7a:115c:a1e0::2", remote)
	if err := a.Apply(t.Context(), networkToken(t, signer, cfg)); err != nil {
		t.Fatal(err)
	}
	var nodes []RegionalNode
	a.relay.grants = map[string]peernetwork.RelayGrant{}
	for _, id := range ids {
		nodes = append(nodes, RegionalNode{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", Region: id, FailureDomain: id, Roles: []string{"relay"}, Transports: []string{"derp_quic"}, EndpointHost: "relay.example.test", EndpointQUICPort: 443, State: "ready", ObservedAt: now, ExpiresAt: now + 600, CapacityObservedAt: now})
		a.relay.grants[id] = peernetwork.RelayGrant{NodeID: id, NodeGeneration: 1, ProcessEpoch: "epoch", ExpiresAt: now + 600}
	}
	a.regional = &RegionalCandidates{IssuedAt: now, ExpiresAt: now + 600, Nodes: nodes}
	r := a.newRegionalRecoveryLocked()
	e := &answeringRegionalEngine{answers: answers, nodes: nodes, recovery: r, peer: newRegionalControl(remote, time.Now), peerKey: remote.Public(), clientKey: a.private.Public()}
	r.engine, r.peerID = e, cfg.Peers[0].Identity.EndpointID
	a.relay.recovery = r
	ctx, cancel := context.WithCancel(t.Context())
	go r.run(ctx)
	t.Cleanup(func() { cancel(); <-r.done })
	return r, e
}

func (r *regionalRecovery) statusNow() RegionalStatus {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status
}

// Windows' clock moves in steps, so an answer from a near relay can take no time at all. The sweep that measured it was
// dropped as invalid, and the relay that carried the data was chosen a sweep later or not at all. The bubble's clock
// stands still while the answer travels.
func TestARelayThatAnswersWithinOneClockStepIsSelected(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, _ := startAnsweringRecovery(t, []string{"relay_away", "relay_near"}, map[string]time.Duration{"relay_near": 0})
		time.Sleep(regionalProbeTimeout) // the relay that does not connect holds the first sweep this long
		if got := r.statusNow(); got.NodeID != "relay_near" || got.Redundancy != RedundancyReduced {
			t.Fatalf("after the first sweep: %+v", got)
		}
	})
}

// startFailover starts with relay_used selected and measured; the others are farther away, relay_near less than relay_far.
func startFailover(t *testing.T) (*regionalRecovery, *answeringRegionalEngine) {
	t.Helper()
	ids := []string{"relay_far", "relay_other", "relay_near", "relay_used"}
	r, e := startAnsweringRecovery(t, ids, map[string]time.Duration{"relay_far": 90 * time.Millisecond, "relay_other": 120 * time.Millisecond, "relay_near": 40 * time.Millisecond, "relay_used": 10 * time.Millisecond})
	time.Sleep(10 * time.Second)
	if got := r.statusNow(); got.NodeID != "relay_used" {
		t.Fatalf("first choice: %+v", got)
	}
	return r, e
}

// leftFor is the relay that replaced relay_used and how long that took.
func (r *regionalRecovery) leftFor() (string, time.Duration) {
	began := time.Now()
	got := r.statusNow()
	for ; got.NodeID == "relay_used" && time.Since(began) < 30*time.Second; got = r.statusNow() {
		time.Sleep(10 * time.Millisecond)
	}
	return got.NodeID, time.Since(began)
}

// A relay that stopped answering was left 8 to 11 s later: a sweep waited out the 5 s timeout of every silent relay, the
// one it was to replace included, and a second one had to follow. Here relay_other dies with it or up to 8 s before: a sweep
// that had its answer from relay_used and waited for relay_other did not look at relay_used again for 5 s.
func TestADeadRelayDoesNotHoldTheChoiceOfTheNext(t *testing.T) {
	for before := time.Duration(0); before <= 8*time.Second; before += 250 * time.Millisecond {
		t.Run(before.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, e := startFailover(t)
				e.set("relay_other", false)
				time.Sleep(before)
				e.set("relay_used", false)
				// Up to 3.6 s to the next sweep and 0.5 s in it.
				if id, took := r.leftFor(); id != "relay_near" || took < regionalAnswerMin || took > 4500*time.Millisecond {
					t.Fatalf("left for %q after %v", id, took)
				}
			})
		})
	}
}

// A lost packet is sent again within the time a sweep waits for the selected relay. Here every second sweep loses its first one.
func TestALostPacketDoesNotMoveThePair(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, e := startFailover(t)
		e.mu.Lock()
		e.loseFirst = "relay_used"
		e.mu.Unlock()
		for range 300 {
			time.Sleep(time.Second)
			if got := r.statusNow(); got.NodeID != "relay_used" {
				t.Fatalf("moved the pair: %+v", got)
			}
		}
	})
}

// A relay connection that broke starts the switch at once, to the best relay known by then; when that one is dead too, the
// others are measured again.
func TestABrokenRelayConnectionMovesThePairAtOnce(t *testing.T) {
	for _, tc := range []struct {
		dead, want string
		within     time.Duration
	}{
		{"relay_used", "relay_near", 500 * time.Millisecond},
		{"relay_near", "relay_far", 3 * time.Second},
	} {
		t.Run("dead "+tc.dead, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, e := startFailover(t)
				e.set(tc.dead, false)
				e.set("relay_used", false)
				e.breakConnection("relay_used")
				if id, took := r.leftFor(); id != tc.want || took > tc.within {
					t.Fatalf("left for %q after %v, want %q within %v", id, took, tc.want, tc.within)
				}
				e.set("relay_used", true)
				time.Sleep(regionalDwell - time.Second)
				if got := r.statusNow(); got.NodeID != tc.want {
					t.Fatalf("back at once to the relay that returned: %+v", got)
				}
			})
		})
	}
	t.Run("connected again", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, e := startFailover(t)
			e.breakConnection("relay_used")
			time.Sleep(20 * time.Second)
			if got := r.statusNow(); got.NodeID != "relay_used" {
				t.Fatalf("moved off a live relay: %+v", got)
			}
		})
	})
}
