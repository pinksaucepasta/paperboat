package selfhost

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
)

// Without region ids the server keeps the closest regions of the kind, the nearest first, and every own server is in the pool. Picking by
// hand narrows both; automatic again, also on Paperboat's regions, undoes that.
func TestAutomaticPairKeepsTheClosestOwnRegions(t *testing.T) {
	f := newPairFixture(t)
	own3 := "own3_" + f.stamp[:8]
	n3 := f.node("n3", own3, 0)
	s3 := f.own("s3", "account", f.owner, n3)
	pair := f.set(f.owner, f.personal, "self_hosted", "", "")
	if !pair.Automatic || pair.Kind != "self_hosted" || pair.Fallback == nil {
		t.Fatalf("automatic pair=%+v", pair)
	}
	if policy := f.pool(f.personal); !slices.Equal(sorted(policy.InstallationIDs...), sorted(f.s1, f.s1b, f.s2, s3)) {
		t.Fatalf("automatic pool=%v, want every own server", policy.InstallationIDs)
	}
	for node, ms := range map[string]int{f.n1: 90, f.n2: 20, n3: 40} {
		f.exec(`INSERT INTO paperboat.machine_node_latency(machine_id,node_id,role,rtt_ms,measured_at) VALUES($1,$2,'edge',$3,now()+interval '1 second')`, f.first, node, ms)
	}
	closest := []string{f.own2, own3}
	// The quick sweep ranks a pair that is new: it was chosen before anything was measured.
	if _, err := edgeset.Sweep(f.ctx, f.store, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if _, regions, _ := f.stored(f.personal); !slices.Equal(regions, closest) {
		t.Fatalf("after the first measurement %v, want %v", regions, closest)
	}
	if pair = f.set(f.owner, f.personal, "self_hosted", f.own1, f.own2); pair.Automatic || pair.Primary.ID != f.own1 {
		t.Fatalf("picked by hand=%+v", pair)
	}
	if policy := f.pool(f.personal); !slices.Equal(sorted(policy.InstallationIDs...), sorted(f.s1, f.s1b, f.s2)) {
		t.Fatalf("pool of a pair picked by hand=%v", policy.InstallationIDs)
	}
	if pair = f.set(f.owner, f.personal, "self_hosted", "", ""); !pair.Automatic || pair.Primary.ID != closest[0] || regionID(pair.Fallback) != closest[1] {
		t.Fatalf("automatic again=%+v, want %v", pair, closest)
	}
	if pair = f.set(f.owner, f.personal, "managed", "", ""); !pair.Automatic || pair.Kind != "managed" || !slices.Contains([]string{f.ra, f.rb, f.rc}, pair.Primary.ID) {
		t.Fatalf("back on Paperboat's=%+v", pair)
	}
	var invalid *InvalidPairError
	if _, err := f.service.SetEdgePair(f.ctx, f.owner, f.personal, "managed", "", f.ra); !errors.As(err, &invalid) {
		t.Fatalf("a backup without a primary: %v", err)
	}
	if _, err := f.service.SetEdgePair(f.ctx, f.member, Scope{Kind: "account", ID: f.owner}, "managed", "", ""); err == nil {
		t.Fatal("another account set the pair")
	}
}

// A relay pool says only whether Paperboat's relays are used too: every own relay is in it, also one added later, never another account's.
func TestRelayPoolIsEveryOwnRelay(t *testing.T) {
	f := newPairFixture(t)
	relay := func(name, account string) string {
		node := f.node(name, "relays_"+f.stamp[:8], 0)
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET roles=ARRAY['relay'],transports=ARRAY['derp_quic'] WHERE id=$1`, node)
		f.exec(`UPDATE paperboat.selfhost_installations SET capability='relay' WHERE id=$1`, f.own(name, "account", account, node))
		return node // also the installation's id
	}
	eligible := func(want map[string]bool) {
		t.Helper()
		for node, expected := range want {
			var ok bool
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.node_pool_eligible($1,$2,'relay')`, node, f.owner).Scan(&ok); err != nil || ok != expected {
				t.Errorf("eligible(%s)=%v err=%v, want %v", node, ok, err, expected)
			}
		}
	}
	set := func(mode string) error {
		_, err := f.service.SetPool(f.ctx, f.owner, "relay", Policy{Mode: mode})
		return err
	}
	foreign := relay("rx", f.other)
	if err := set("self-hosted-only"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("only my relays without one: %v", err)
	}
	first := relay("r1", f.owner)
	for _, mode := range []string{"self-hosted-only", "managed-only", "mixed", "self-hosted-only"} {
		if err := set(mode); err != nil {
			t.Fatal(err)
		}
		eligible(map[string]bool{first: mode != "managed-only", foreign: false, f.ma1: mode != "self-hosted-only"})
	}
	later := relay("r2", f.owner)
	eligible(map[string]bool{first: true, later: true, foreign: false, f.ma1: false})
	policy, err := f.service.Pool(f.ctx, f.owner, "relay")
	if err != nil || policy.Mode != "self-hosted-only" || !slices.Equal(policy.InstallationIDs, sorted(first, later)) {
		t.Fatalf("relay pool=%+v err=%v", policy, err)
	}
	if _, err = f.service.SetPool(f.ctx, f.owner, "relay", Policy{Mode: "mixed", InstallationIDs: []string{first}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a relay pool that names relays: %v", err)
	}
}
