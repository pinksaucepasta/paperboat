package selfhost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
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
	if policy := f.pool(f.personal); !slices.Equal(sorted(policy.InstallationIDs...), sorted(f.s1, f.s1b, f.s2, s3)) { // s3 keeps its region's ports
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
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.relay_workspace_eligible_v1($1,$2,NULL)`, node, f.owner).Scan(&ok); err != nil || ok != expected {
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

// A TCP or UDP tunnel keeps its address when its region leaves the pair: the edges there keep its port and may forward to the ones that
// hold the machine. By hand and for Paperboat's regions alike.
func TestAPairWithoutTheEntryRegionKeepsItsPortsReachable(t *testing.T) {
	f := newPairFixture(t)
	own3 := "own3_" + f.stamp[:8]
	f.own("s3", "account", f.owner, f.node("n3", own3, 0))
	text := func(query string, args ...any) (out string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, query, args...).Scan(&out); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
		return out
	}
	endpoint := testutil.EndpointID("ports:" + f.stamp)
	tunnel := "tunnel_ports_" + f.stamp
	f.exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'game','paused',$3,$4,$5,'actor')`, tunnel, f.owner, endpoint, "https://"+testutil.EndpointLabel(endpoint)+".example.test", f.first)
	t.Cleanup(func() {
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.tunnels WHERE id=$1`, tunnel)
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:'||$1`, f.owner)
	})
	testutil.OwnRegionDomain(t, f.store.SQL(), f.owner, "", f.own1)
	for _, c := range []struct{ kind, entry, node, a, b string }{{"self_hosted", f.own1, f.n1, f.own2, own3}, {"managed", f.ra, f.ma1, f.rb, f.rc}} {
		f.exec(`UPDATE paperboat.tunnels SET desired_state='paused' WHERE id=$1`, tunnel)
		f.exec(`DELETE FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, tunnel)
		f.set(f.owner, f.personal, c.kind, c.entry, c.a)
		f.exec(`UPDATE paperboat.tunnels SET entry_region=$2,desired_state='active' WHERE id=$1`, tunnel, c.entry)
		f.exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port) VALUES('ports_'||$1,$1,'tcp','tcp','managed','managed.example.test','tcp','127.0.0.1:22',false,'actor','actor','listener_'||$1,29017)`, tunnel)
		f.set(f.owner, f.personal, c.kind, c.a, c.b)
		if entry := text(`SELECT entry_region FROM paperboat.tunnels WHERE id=$1`, tunnel); entry != c.entry {
			t.Errorf("%s: the tunnel moved from %s to %s", c.kind, c.entry, entry)
		}
		// The edge listens for the entries it is told; this one names the tunnel's region.
		if held := text(`SELECT (paperboat.edge_entry_v1($2,t.account_id,NULL,t.entry_region)=ANY(paperboat.node_entries_v1($2)))::text FROM paperboat.tunnels t WHERE t.id=$1`, tunnel, c.node); held != "true" {
			t.Errorf("%s: the edge of the entry region no longer has the tunnel's address", c.kind)
		}
		if c.kind == "self_hosted" {
			if member := text(`SELECT EXISTS(SELECT 1 FROM paperboat.own_edge_members_v1 WHERE scope_id=$1 AND node_id=$2)::text`, f.owner, c.node); member != "true" {
				t.Error("the edge of the entry region may no longer forward for the workspace")
			}
		}
	}
}

// A region takes edgesPerRegion edges beside any number of nodes that run only a relay; one more edge is refused, in another region it is not.
func TestAFullRegionRefusesOneMoreEdge(t *testing.T) {
	f := newPairFixture(t)
	room := func(scope Scope, region string) error {
		return f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error { return regionHasRoom(findTx(ctx, tx), scope, region, "") })
	}
	server := func(name string, edge bool) string { // a node of the owner in own1 whose edge is switched on or off
		id := "srv_" + name + f.stamp
		f.exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address,runs_tunnels) VALUES($1,'account',$2,$3,$3,$4,'203.0.113.7',$5)`, id, f.owner, name, f.own1, edge)
		t.Cleanup(func() { _, _ = f.store.SQL().Exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, id) })
		return id
	}
	for i := range edgesPerRegion {
		name := fmt.Sprintf("relay%d", i)
		f.exec(`UPDATE paperboat.selfhost_installations SET capability='relay' WHERE id=$1`, f.own(name, "account", f.owner, f.node(name, f.own1, 0)))
	}
	off := server("off", false)
	f.exec(`UPDATE paperboat.selfhost_installations SET server_id=$2 WHERE id=$1`, f.own("off", "account", f.owner, f.node("off", f.own1, 0)), off)
	for i := range edgesPerRegion - 2 { // s1 and s1b are there
		if err := room(f.personal, f.own1); err != nil {
			t.Fatalf("node %d: %v", i+3, err)
		}
		name := fmt.Sprintf("full%d", i)
		f.own(name, "account", f.owner, f.node(name, f.own1, 0))
	}
	full := fmt.Sprintf("This region already has %d edges", edgesPerRegion)
	want := full + ", the most a region can have. Choose another region."
	if err := room(f.personal, f.own1); !errors.Is(err, ErrLimit) || err.Error() != want {
		t.Fatalf("a full region: %v", err)
	}
	if join, _, err := f.service.CreateJoin(f.ctx, f.owner, f.personal, f.own1, "9", "Ninth", false); err != nil || join.Notice != full+". The new node will run a relay only." {
		t.Fatalf("an install line for a full region: %q %v", join.Notice, err)
	}
	relayOnly := server("only", true)
	f.exec(`UPDATE paperboat.selfhost_installations SET server_id=$2 WHERE id=$1`, "relay0_"+f.stamp, relayOnly)
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return regionHasRoom(findTx(ctx, tx), f.personal, f.own1, relayOnly)
	}); err != nil {
		t.Fatalf("a node that runs only a relay: %v", err)
	}
	on := true
	if _, err := f.service.ChangeServer(f.ctx, f.owner, f.personal, off, ServerChange{Tunnels: &on}, false); !errors.Is(err, ErrLimit) {
		t.Fatalf("an edge switched on in a full region: %v", err)
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='retired',ready=false WHERE id=$1`, "full0_"+f.stamp)
	if now, err := f.service.ChangeServer(f.ctx, f.owner, f.personal, off, ServerChange{Tunnels: &on}, false); err != nil || !now.Tunnels.On {
		t.Fatalf("an edge switched on where one left: %+v %v", now.Tunnels, err)
	}
	if err := room(f.personal, f.own2); err != nil {
		t.Fatalf("another region: %v", err)
	}
	if err := room(Scope{Kind: "account", ID: f.other}, f.own1); err != nil {
		t.Fatalf("another account's region of the same name: %v", err)
	}
	for i := range edgesPerRegion {
		name := fmt.Sprintf("managed%d", i)
		id := f.own(name, "account", f.owner, f.node(name, f.rb, 0))
		f.exec(`UPDATE paperboat.selfhost_installations SET scope_kind='global',scope_id='global' WHERE id=$1`, id)
	}
	if err := room(Scope{Kind: "global", ID: "global"}, f.rb); !errors.Is(err, ErrLimit) {
		t.Fatalf("a full region of nodes for everyone: %v", err)
	}
}
