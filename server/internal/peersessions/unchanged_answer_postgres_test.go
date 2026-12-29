package peersessions

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

type countingSigner struct {
	meshTestSigner
	n *atomic.Int64
}

type grantSigner struct {
	meshTestSigner
	generations *[]uint64
}

func (g grantSigner) SignRelayGrant(grant peernetwork.RelayGrant) (string, error) {
	*g.generations = append(*g.generations, grant.Generation)
	return "grant", nil
}

func (c countingSigner) SignNetworkConfiguration(claims peernetwork.Configuration) (string, error) {
	c.n.Add(1)
	return c.meshTestSigner.SignNetworkConfiguration(claims)
}

// An account-wide invalidation woke every endpoint of a 200-machine account, and each renewal bumped its generation
// and signed again although nothing it holds changed: N bumps and N signatures per account change. A renewal whose
// answer matches the configuration it holds is now answered unchanged, without either; a real change (one machine
// publishes endpoints, every peer names it) still bumps and signs for the endpoints it changes.
func TestAccountWideInvalidationSignsOnlyChangedEndpointsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	store := openMeshTestStore(t, ctx)
	s := fmt.Sprint(time.Now().UnixNano())
	account := "unchanged_user_" + s
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
	})
	const machines = 200
	seedMeshMachines(t, ctx, store, account, 0, machines-1)
	var signs atomic.Int64
	service, err := NewNetworkService(store, countingSigner{n: &signs}, "https://issuer.example.test")
	if err != nil {
		t.Fatal(err)
	}
	usePolicyCache(t, service, store)
	held := map[string]uint64{}
	generations := func() int64 {
		var n int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(config_generation),0) FROM paperboat.peer_network_identities WHERE user_id=$1`, account).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	round := func(name string, base bool) (signed, bumped, unchanged int64) {
		t.Helper()
		s0, g0 := signs.Load(), generations()
		for i := range machines {
			id := fmt.Sprintf("%s_m_%d", account, i)
			in := NetworkConfigRequest{OperationID: fmt.Sprintf("unch_%s_%s_%d", s, name, i), UserID: account, EndpointID: id, Authority: AuthorityUntilRevoked}
			if base {
				in.BaseGeneration = held[id]
			}
			var trace configTrace
			r, err := service.configuration(ctx, in, &trace)
			if err != nil {
				t.Fatalf("%s %d: %v", name, i, err)
			}
			switch {
			case r.Unchanged:
				unchanged++
			case r.ConfigurationDelta != nil:
				held[id] = r.ConfigurationDelta.Configuration.Generation
			default:
				held[id] = peernetwork.ConfigurationGeneration(r.Configuration)
			}
		}
		signed, bumped = signs.Load()-s0, generations()-g0
		t.Logf("RESULT %s, %d endpoints: %d signatures, %d generation bumps, %d unchanged", name, machines, signed, bumped, unchanged)
		return
	}
	round("first", false)
	if signed, bumped, _ := round("invalidation without base (before)", false); signed != machines || bumped != machines {
		t.Fatalf("a full renewal signed %d and bumped %d, want %d each", signed, bumped, machines)
	}
	service.cache.reset(true)
	if signed, bumped, unchanged := round("invalidation with base (after)", true); signed != 0 || bumped != 0 || unchanged != machines {
		t.Fatalf("an invalidation that changed nothing signed %d, bumped %d, answered %d unchanged", signed, bumped, unchanged)
	}
	// One machine publishes its endpoints: every other endpoint's configuration names them, so each signs once.
	var trace configTrace
	published, err := service.configuration(ctx, NetworkConfigRequest{OperationID: "unch_publish_" + s, UserID: account, EndpointID: account + "_m_0",
		Endpoints: []string{"198.51.100.7:41641"}, Authority: AuthorityUntilRevoked}, &trace)
	if err != nil {
		t.Fatal(err)
	}
	held[account+"_m_0"] = peernetwork.ConfigurationGeneration(published.Configuration)
	signed, bumped, _ := round("one real change", true)
	if signed > machines || bumped > machines {
		t.Fatalf("one change signed %d and bumped %d for %d endpoints", signed, bumped, machines)
	}
	if again, bumpedAgain, unchanged := round("repeat after the change", true); again != 0 || bumpedAgain != 0 || unchanged != machines {
		t.Fatalf("a repeat signed %d, bumped %d, answered %d unchanged", again, bumpedAgain, unchanged)
	}
}

// An unchanged answer kept a relay candidate set whose observations had aged out, so the client, which renews as its
// observations age (tailnet regionalRenewalAfter), renewed every 4 s (pbvm4 2026-12-02). A renewal whose last answer's
// observations are half RegionalObservationMaxAge old is now re-signed with fresh ones; a younger one stays unchanged.
func TestRenewalWithAgedRelayObservationsIsResignedOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	store := openMeshTestStore(t, ctx)
	account := "aged_obs_user_" + fmt.Sprint(time.Now().UnixNano())
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, account)
	})
	seedMeshMachines(t, ctx, store, account, 0, 1)
	var grants []uint64
	service, err := NewNetworkService(store, grantSigner{generations: &grants}, "https://issuer.example.test")
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now().UTC().Truncate(time.Second)
	service.now = func() time.Time { return clock }
	relay := func(observed time.Time) { // the relay row the server reads now, last observed at observed
		service.nodes.entries = map[string]relayNodeEntry{account + "\x00": {at: clock, rows: []relayNodeRow{{id: "relay_1", processEpoch: "epoch_1", region: "eu", failureDomain: "eu_a",
			host: "relay.example.test", state: "ready", nodeGeneration: 1, roles: []byte(`["relay"]`), transports: []byte(`["derp_quic"]`), tcpPort: 443, quicPort: 443,
			observed: observed, expires: observed.Add(time.Minute), capacityAt: observed, relay: true}}}}
	}
	endpoint := account + "_m_0"
	renew := func(n int, base uint64) NetworkConfigResult {
		t.Helper()
		r, err := service.configuration(ctx, NetworkConfigRequest{OperationID: fmt.Sprintf("aged_%s_%d", account, n), UserID: account, EndpointID: endpoint, BaseGeneration: base, Authority: AuthorityUntilRevoked}, &configTrace{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	signedAt := clock
	relay(signedAt)
	first := renew(0, 0)
	held := peernetwork.ConfigurationGeneration(first.Configuration)
	if first.CandidateSet == "" || held == 0 {
		t.Fatal("first answer has no configuration or candidate set")
	}
	clock = clock.Add(peernetwork.RegionalObservationMaxAge/2 - time.Second)
	relay(signedAt) // the same row: no heartbeat since
	if r := renew(1, held); !r.Unchanged {
		t.Fatalf("a renewal with young observations got %+v, want unchanged", r)
	}
	clock = clock.Add(time.Second)
	relay(clock) // a heartbeat since
	r := renew(2, held)
	if r.Unchanged || r.CandidateSet == "" {
		t.Fatalf("a renewal with observations %v old was not re-signed: unchanged %v", peernetwork.RegionalObservationMaxAge/2, r.Unchanged)
	}
	if got := service.sent.sent[endpoint].observed; !got.Equal(clock) {
		t.Fatalf("re-signed answer records observations from %v, want %v", got, clock)
	}

	// A relay fence (G-45, 2026-12-02: "fence (generation 17, held 20)") raises relay_revocation_generation above
	// every grant held; the renewal after it must carry grants at or above that floor, never Unchanged.
	if held = peernetwork.ConfigurationGeneration(r.Configuration); r.ConfigurationDelta != nil {
		held = r.ConfigurationDelta.Configuration.Generation
	}
	var floor uint64
	if err := store.SQL().QueryRowContext(ctx, `UPDATE paperboat.peer_network_identities SET relay_revocation_generation=config_generation+1, config_generation=config_generation+1 WHERE user_id=$1 AND endpoint_id=$2 RETURNING relay_revocation_generation`, account, endpoint).Scan(&floor); err != nil {
		t.Fatal(err)
	}
	grants = nil
	if r := renew(3, held); r.Unchanged || len(r.RelayGrants) == 0 || len(grants) == 0 {
		t.Fatalf("the renewal after a relay fence got unchanged %v, %d grants", r.Unchanged, len(r.RelayGrants))
	}
	for _, g := range grants {
		if g < floor {
			t.Fatalf("a grant after the fence has generation %d, below the fence floor %d", g, floor)
		}
	}
}
