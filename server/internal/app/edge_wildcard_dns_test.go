package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

type recordedWildcards struct {
	mu    sync.Mutex
	calls []tunnelcert.DesiredAddressPublication
}

func (p *recordedWildcards) Reconcile(_ context.Context, d tunnelcert.DesiredAddressPublication) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, d)
	return nil
}

func (p *recordedWildcards) reset() { p.calls = nil }

func (p *recordedWildcards) of(hostname string) []tunnelcert.DesiredAddressPublication {
	return slices.DeleteFunc(slices.Clone(p.calls), func(d tunnelcert.DesiredAddressPublication) bool { return d.Hostname != hostname })
}

type wildcardFixture struct {
	t         *testing.T
	store     *db.DB
	stamp     string
	published *recordedWildcards
	wildcard  *edgeWildcards
	now       time.Time
}

func newWildcardFixture(t *testing.T) *wildcardFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err = db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	f := &wildcardFixture{t: t, store: store, stamp: fmt.Sprint(time.Now().UnixNano()), published: &recordedWildcards{}, now: time.Now()}
	cfg := config.Config{RuntimeBaseDomain: "runtime.example.test", Tunnel: config.Tunnel{BaseDomain: "tunnel.example.test"}}
	cfg.NodeCapacity = config.Default().NodeCapacity
	cfg.Certificates.ManageEdgeWildcards = true
	f.wildcard = newEdgeWildcards(store, cfg, f.published)
	f.wildcard.now = func() time.Time { return f.now }
	f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'On',true),($2,'Off',false)`, "wc_on_"+f.stamp, "wc_off_"+f.stamp)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.operator_regions WHERE id IN ($1,$2)`, "wc_on_"+f.stamp, "wc_off_"+f.stamp)
	})
	return f
}

func (f *wildcardFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatalf("%v: %s", err, query)
	}
}

// node adds a ready, verified managed edge named n<name>; mutate then changes it with a SQL SET clause.
func (f *wildcardFixture) node(name, v4, v6, region, mutate string) string {
	id := "nwc_" + name + "_" + f.stamp
	f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,roles,registry_expires_at,region,failure_domain,transports,capacity_used,capacity_observed_at,public_ingress_ipv4,public_ingress_ipv6,public_ingress_verified_at) VALUES($1,'test','1.0','epoch','ready',true,now(),ARRAY['edge'],now()+interval '1 hour','test','test',ARRAY['http3','http2'],0,now(),nullif($2,'')::inet,nullif($3,'')::inet,now())`, id, v4, v6)
	if region != "" {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET region=$2 WHERE id=$1`, id, region) // the serving set ranks by this column
		f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'\x00','managed fixture','tunnel','global','global',$1,true)`, id)
	}
	if mutate != "" {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET `+mutate+` WHERE id=$1`, id)
	}
	f.t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, id)
		f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id)
	})
	return id
}

func (f *wildcardFixture) sync() {
	f.t.Helper()
	if err := f.wildcard.Sync(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *wildcardFixture) want(addresses ...string) {
	f.t.Helper()
	for _, name := range []string{"*.tunnel.example.test", "*.runtime.example.test"} {
		got := f.published.of(name)
		if len(got) != 1 {
			f.t.Fatalf("%s: %d publications, want 1", name, len(got))
		}
		d := got[0]
		if d.Hostname != name || d.Owner != "edge_wildcard:"+name || !slices.Equal(d.Addresses, addresses) || d.ReadinessVersion != "edge-heartbeat" || !d.IPv6ReachabilityVerified {
			f.t.Fatalf("%s published %+v, want addresses %v", name, d, addresses)
		}
		if until := d.ValidUntil.Sub(d.ObservedAt); until != edgeWildcardValidity {
			f.t.Fatalf("%s valid for %v", name, until)
		}
	}
}

func TestEdgeWildcardPublishesReadyNodesOnly(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	f.node("a", "203.0.113.1", "2001:db8::1", on, "")
	f.node("b", "203.0.113.2", "", on, "")
	f.node("registered", "203.0.113.10", "", on, "state='registered',ready=false")
	f.node("stale", "203.0.113.11", "", on, "last_heartbeat_at=now()-interval '1 minute'")
	f.node("unverified", "203.0.113.12", "", on, "public_ingress_verified_at=NULL")
	f.node("disabled", "203.0.113.13", "", "wc_off_"+f.stamp, "")
	f.node("retired", "203.0.113.14", "", on, "")
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='retired' WHERE id=$1`, "nwc_retired_"+f.stamp)
	f.node("selfhosted", "203.0.113.15", "", "", "") // no managed authority row: an owner's own server
	f.node("relay", "203.0.113.16", "", on, "roles=ARRAY['relay']")
	f.sync()
	f.want("203.0.113.1", "2001:db8::1", "203.0.113.2")
}

func TestEdgeWildcardDropsDrainingNode(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	f.node("a", "203.0.113.1", "", on, "")
	drained := f.node("b", "203.0.113.2", "2001:db8::2", on, "")
	f.sync()
	f.want("203.0.113.1", "203.0.113.2", "2001:db8::2")
	f.published.reset()
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+interval '10 minutes' WHERE id=$1`, drained)
	f.sync()
	f.want("203.0.113.1")
}

func TestEdgeWildcardNeverPublishesEmptySet(t *testing.T) {
	f := newWildcardFixture(t)
	id := f.node("a", "203.0.113.1", "", "wc_on_"+f.stamp, "")
	f.sync()
	f.want("203.0.113.1")
	f.published.reset()
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false WHERE id=$1`, id)
	f.sync()
	if len(f.published.calls) != 0 {
		t.Fatalf("an empty set was published: %+v", f.published.calls)
	}
}

func TestEdgeWildcardRefreshesAfterWindow(t *testing.T) {
	f := newWildcardFixture(t)
	f.node("a", "203.0.113.1", "", "wc_on_"+f.stamp, "")
	f.sync()
	f.want("203.0.113.1")
	f.published.reset()
	f.now = f.now.Add(edgeWildcardRefresh - time.Second)
	f.sync()
	if len(f.published.calls) != 0 {
		t.Fatal("an unchanged set was published again inside the refresh window")
	}
	f.now = f.now.Add(2 * time.Second)
	f.sync()
	f.want("203.0.113.1")
}

// setLoad stores a node's latest self-report: sustained CPU and, when conns >= 0, its connection count.
func (f *wildcardFixture) setLoad(id string, cpu float64, conns int, reportedAgo time.Duration) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,cpu_sustained_percent,connections,reported_at) VALUES($1,'edge','epoch',$2,nullif($3,-1),now()-make_interval(secs=>$4::float8))
ON CONFLICT (node_id) DO UPDATE SET cpu_sustained_percent=excluded.cpu_sustained_percent,connections=excluded.connections,reported_at=excluded.reported_at`, id, cpu, conns, reportedAgo.Seconds())
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.node_capacity WHERE node_id=$1`, id) })
}

func loadOf(v float64) *float64 { return &v }

func TestSelectByLoadTable(t *testing.T) {
	node := func(id, region string, load *float64) loadNode { return loadNode{id: id, region: region, load: load} }
	steady := node("b", "r", loadOf(10))
	for _, tc := range []struct {
		name string
		prev bool // the previous decision for node a
		load *float64
		out  bool
	}{
		{"84 stays in", false, loadOf(84), false},
		{"85 goes out", false, loadOf(85), true},
		{"75 stays out", true, loadOf(75), true},
		{"70 stays out", true, loadOf(70), true},
		{"69 comes back", true, loadOf(69), false},
		{"84 does not flap back out", false, loadOf(84), false},
		{"unknown load stays in", false, nil, false},
		{"unknown load of a node that was out comes back", true, nil, false},
	} {
		got, _ := selectByLoad([]loadNode{node("a", "r", tc.load), steady}, map[string]bool{"a": tc.prev}, 85, 70)
		if got["a"] != tc.out || got["b"] {
			t.Errorf("%s: decisions %v, want a out=%v and b in", tc.name, got, tc.out)
		}
	}
	// A region is never left empty: the least loaded node of r1 (tie by input order) stays; r2 is decided on its own.
	nodes := []loadNode{
		node("a", "r1", loadOf(90)), node("b", "r1", loadOf(95)), node("c", "r1", loadOf(90)),
		node("d", "r2", loadOf(10)), node("e", "r2", loadOf(99)),
	}
	got, _ := selectByLoad(nodes, map[string]bool{}, 85, 70)
	if got["a"] || !got["b"] || !got["c"] || got["d"] || !got["e"] {
		t.Fatalf("regions: decisions %v", got)
	}
	// The same rule on relays: a single relay of a region stays however loaded it is.
	if got, _ = selectByLoad([]loadNode{node("r1", "x", loadOf(100))}, map[string]bool{"r1": true}, 85, 70); got["r1"] {
		t.Fatalf("the last relay of a region was left out: %v", got)
	}
}

// The node kept because its whole region was over is still over: the state a round starts from is the threshold
// decision, not the forced one, so it returns only below the in threshold while another node serves.
func TestSelectByLoadForcedSurvivorKeepsThreshold(t *testing.T) {
	node := func(id string, load float64) loadNode { return loadNode{id: id, region: "r", load: loadOf(load)} }
	held, over := selectByLoad([]loadNode{node("a", 90), node("b", 88)}, map[string]bool{}, 85, 70)
	if !held["a"] || held["b"] || !over["a"] || !over["b"] {
		t.Fatalf("round 1: held %v over %v, want b kept in rotation while both stay over", held, over)
	}
	held, over = selectByLoad([]loadNode{node("a", 60), node("b", 80)}, over, 85, 70)
	if held["a"] || !held["b"] || over["a"] || !over["b"] {
		t.Fatalf("round 2: held %v over %v, want a serving and b held out (80 is not below 70)", held, over)
	}
}

func TestWildcardLoadStatePersistsAcrossWorkers(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	a, b := f.node("a", "203.0.113.1", "", on, ""), f.node("b", "203.0.113.2", "", on, "")
	f.setLoad(a, 10, -1, 0)
	f.setLoad(b, 90, -1, 0)
	f.sync()
	f.want("203.0.113.1")
	var out bool
	if err := f.store.SQL().QueryRow(`SELECT out_for_load FROM paperboat.node_load_out WHERE node_id=$1`, b).Scan(&out); err != nil || !out {
		t.Fatalf("stored decision for the overloaded node: %v %v", out, err)
	}
	// A new worker (a leader change) starts with no memory: 75 % is between the thresholds, so the stored decision holds.
	f.setLoad(b, 75, -1, 0)
	second := *f.wildcard
	second.reconciled = nil
	f.wildcard = &second
	f.published.reset()
	f.sync()
	f.want("203.0.113.1")
	f.setLoad(b, 60, -1, 0)
	f.published.reset()
	f.sync()
	f.want("203.0.113.1", "203.0.113.2")
	// A node that leaves the ready set forgets its decision.
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false WHERE id=$1`, b)
	f.sync()
	var rows int
	if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.node_load_out WHERE node_id=$1`, b).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a drained node kept its decision: %d %v", rows, err)
	}
}

// A node's load is its sustained CPU: a relay or edge has no connection limit, so the connection count (which the node
// reports for the capacity page) is not a share of anything.
func TestNodeLoadPercentIsTheSustainedCPU(t *testing.T) {
	f := newWildcardFixture(t)
	id := f.node("a", "203.0.113.1", "", "wc_on_"+f.stamp, "capacity_used=20")
	load := func() *float64 {
		f.t.Helper()
		var v *float64
		if err := f.store.SQL().QueryRow(`SELECT paperboat.node_load_percent($1)::float8`, id).Scan(&v); err != nil {
			f.t.Fatal(err)
		}
		return v
	}
	if load() != nil {
		t.Fatal("a node with no report has a load")
	}
	f.setLoad(id, 30, 6000, 0)
	if v := load(); v == nil || *v != 30 {
		t.Fatalf("cpu 30 with 6000 connections: %v", v)
	}
	f.setLoad(id, 5, 90, 0)
	if v := load(); v == nil || *v != 5 {
		t.Fatalf("cpu 5 with 90 connections: %v", v)
	}
	f.setLoad(id, 99, 90, 3*time.Minute)
	if load() != nil {
		t.Fatal("a report older than two minutes still counts")
	}
}

// relay adds a ready managed relay named name to region with the given sustained CPU (a negative cpu: no report).
func (f *wildcardFixture) relay(name, region string, cpu float64) string {
	id := f.node(name, "", "", region, "roles=ARRAY['relay']")
	if cpu >= 0 {
		f.setRelayLoad(id, cpu)
	}
	return id
}

func (f *wildcardFixture) setRelayLoad(id string, cpu float64) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,cpu_sustained_percent,reported_at) VALUES($1,'relay','epoch',$2,now())
ON CONFLICT (node_id) DO UPDATE SET cpu_sustained_percent=excluded.cpu_sustained_percent,reported_at=excluded.reported_at`, id, cpu)
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.node_capacity WHERE node_id=$1`, id) })
}

func (f *wildcardFixture) relayLoad() *relayLoad {
	cfg := config.Config{}
	cfg.NodeCapacity = config.Default().NodeCapacity
	return newRelayLoad(f.store, cfg)
}

// outNodes lists the nodes the relay load rule currently holds out.
func (f *wildcardFixture) outNodes() []string {
	f.t.Helper()
	rows, err := f.store.SQL().Query(`SELECT node_id FROM paperboat.node_load_out WHERE out_for_load AND node_id LIKE '%'||$1 ORDER BY node_id`, f.stamp)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			f.t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

func TestRelayLoadNeverLeavesARegionEmpty(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	a, b, c := f.relay("a", on, 90), f.relay("b", on, 95), f.relay("c", on, 88)
	solo := f.relay("solo", "wc_off_"+f.stamp, 99) // a disabled region: not decided on at all
	if err := f.relayLoad().Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.outNodes(); !slices.Equal(got, []string{a, b}) {
		t.Fatalf("held out %v, want %v: all three are above 85, the least loaded (%s) stays", got, []string{a, b}, c)
	}
	var rows int
	if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.node_load_out WHERE node_id=$1`, solo).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a relay in a disabled region was decided on: %d %v", rows, err)
	}
	// Next round c (88 -> 80) was kept only because all three were over: it is still judged against 70, so a (79), now
	// the least loaded of three over nodes, is the survivor, not c.
	f.setRelayLoad(a, 79)
	f.setRelayLoad(c, 80)
	if err := f.relayLoad().Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.outNodes(); !slices.Equal(got, []string{b, c}) {
		t.Fatalf("second round held out %v, want %v: the survivor is %s (79), not %s (80)", got, []string{b, c}, a, c)
	}
}

// A relay has no connection limit, so many connections at low CPU keep it in rotation; only sustained CPU takes it out.
func TestRelayLoadIgnoresConnectionCount(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	busy, hot := f.relay("busy", on, 5), f.relay("hot", on, 95)
	f.exec(`UPDATE paperboat.node_capacity SET connections=5000 WHERE node_id=$1`, busy)
	if err := f.relayLoad().Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.outNodes(); !slices.Equal(got, []string{hot}) {
		t.Fatalf("held out %v, want only %s: %s has 5000 connections at 5%% CPU and stays", got, hot, busy)
	}
}

func TestRelayLoadStatePersistsAcrossWorkers(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	f.relay("a", on, 10)
	b := f.relay("b", on, 90)
	selfHosted := f.node("own", "", "", "", "roles=ARRAY['relay']") // no managed authority row
	f.setRelayLoad(selfHosted, 99)
	sync := func() {
		f.t.Helper()
		if err := f.relayLoad().Sync(context.Background()); err != nil { // a new worker each time: no memory
			f.t.Fatal(err)
		}
	}
	sync()
	if got := f.outNodes(); !slices.Equal(got, []string{b}) {
		t.Fatalf("held out %v, want only %s (a self-hosted owner's relay never takes part)", got, b)
	}
	f.setRelayLoad(b, 75) // between the thresholds: the stored decision holds
	sync()
	if got := f.outNodes(); !slices.Equal(got, []string{b}) {
		t.Fatalf("at 75 held out %v, want %s still out", got, b)
	}
	f.setRelayLoad(b, 60)
	sync()
	if got := f.outNodes(); len(got) != 0 {
		t.Fatalf("at 60 held out %v, want none", got)
	}
	f.setRelayLoad(b, 90)
	sync()
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='draining',ready=false WHERE id=$1`, b)
	sync() // a node that leaves the ready set forgets its decision
	var rows int
	if err := f.store.SQL().QueryRow(`SELECT count(*) FROM paperboat.node_load_out WHERE node_id=$1`, b).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("a drained relay kept its decision: %d %v", rows, err)
	}
}

// dual adds a dual-stack node of the family's numbering: n<i> has 203.0.113.<i> and 2001:db8::<i>.
func (f *wildcardFixture) dual(name string, i int, region, mutate string) string {
	return f.node(name, fmt.Sprintf("203.0.113.%d", i), fmt.Sprintf("2001:db8::%d", i), region, mutate)
}

// A node held out for load takes its A and its AAAA out of the answer together, and brings both back (85 out, 70 in).
func TestEdgeWildcardLoadRuleKeepsBothFamilies(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	a, b := f.dual("a", 1, on, ""), f.dual("b", 2, on, "")
	f.setLoad(a, 90, -1, 0)
	f.setLoad(b, 10, -1, 0)
	f.sync()
	f.want("203.0.113.2", "2001:db8::2")
	f.published.reset()
	f.setLoad(a, 75, -1, 0) // between the thresholds the decision holds: still out with both families, so nothing is republished
	f.sync()
	if len(f.published.calls) != 0 {
		t.Fatalf("a node at 75 %% came back or the set was rewritten: %+v", f.published.calls)
	}
	f.setLoad(a, 60, -1, 0)
	f.sync()
	f.want("203.0.113.1", "2001:db8::1", "203.0.113.2", "2001:db8::2")
}

// All of a region's nodes above the out threshold: the least loaded stays with its A and AAAA, the others leave with both.
func TestEdgeWildcardNeverEmptiesRegionWithBothFamilies(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	a, b, c := f.dual("a", 1, on, ""), f.dual("b", 2, on, ""), f.dual("c", 3, on, "")
	f.setLoad(a, 90, -1, 0)
	f.setLoad(b, 95, -1, 0)
	f.setLoad(c, 88, -1, 0)
	f.sync()
	f.want("203.0.113.3", "2001:db8::3")
}

// The cap on the answer cuts the last of each region's ranks, not whole regions and not the highest node ids: regions
// of 6, 3 and 2 nodes have no per-region cap (all 11 serve), and a cap of 8 takes ranks round-robin across regions.
func TestWildcardCapIsPerRegionNotByNodeId(t *testing.T) {
	f := newWildcardFixture(t)
	var logs bytes.Buffer
	f.wildcard.log = slog.New(slog.NewTextHandler(&logs, nil))
	regions := map[string]int{"wc_a_" + f.stamp: 6, "wc_b_" + f.stamp: 3, "wc_c_" + f.stamp: 2}
	next := 1
	address := map[string]string{} // "<region>/<rank>" -> its IPv4
	for _, region := range []string{"wc_a_" + f.stamp, "wc_b_" + f.stamp, "wc_c_" + f.stamp} {
		f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Cap',true)`, region)
		t.Cleanup(func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations i USING paperboat.control_tunnel_nodes n WHERE n.id=i.node_id AND n.region=$1`, region)
			f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
		})
		for rank := 1; rank <= regions[region]; rank++ {
			// Node ids sort by rank within a region; lowest-id-first over all regions would give a six nodes and c none.
			address[fmt.Sprintf("%s/%d", region, rank)] = fmt.Sprintf("203.0.113.%d", next)
			f.node(fmt.Sprintf("%s%d", region[3:4], rank), fmt.Sprintf("203.0.113.%d", next), "", region, "")
			next++
		}
	}
	a, b, c := "wc_a_"+f.stamp, "wc_b_"+f.stamp, "wc_c_"+f.stamp
	at := func(region string, ranks ...int) (out []string) {
		for _, rank := range ranks {
			out = append(out, address[fmt.Sprintf("%s/%d", region, rank)])
		}
		return out
	}
	// No cap in play: every live node of every region (a: 1-6, b: 1-3, c: 1-2), round-robin by rank then region.
	f.wildcard.maxNodes = 32
	f.sync()
	var want []string
	want = append(want, at(a, 1)...)
	want = append(want, at(b, 1)...)
	want = append(want, at(c, 1)...)
	want = append(want, at(a, 2)...)
	want = append(want, at(b, 2)...)
	want = append(want, at(c, 2)...)
	want = append(want, at(a, 3)...)
	want = append(want, at(b, 3)...)
	want = append(want, at(a, 4)...)
	want = append(want, at(a, 5)...)
	want = append(want, at(a, 6)...)
	f.want(want...)
	if bytes.Contains(logs.Bytes(), []byte("edge_wildcard_dns_truncated")) {
		t.Fatalf("truncation logged without a cut: %s", logs.String())
	}
	// A cap of 8 cuts the last ranks of a (4-6) and keeps every region: 11 serving nodes, the last 3 are dropped.
	f.wildcard.maxNodes = 8
	f.wildcard.reconciled = nil
	f.published.reset()
	f.sync()
	f.want(want[:8]...)
	f.published.reset()
	f.wildcard.reconciled = nil
	f.sync()
	if n := bytes.Count(logs.Bytes(), []byte("edge_wildcard_dns_truncated")); n != 1 {
		t.Fatalf("truncation logged %d times for one unchanged count, want once: %s", n, logs.String())
	}
}

// Edges whose ingress is not verified hold no serving rank: four of them with lower ids do not push a region's
// verified edge out of the serving set.
func TestEdgeWildcardUnverifiedEdgesDoNotTakeServingRanks(t *testing.T) {
	f := newWildcardFixture(t)
	on := "wc_on_" + f.stamp
	for i := 1; i <= 4; i++ {
		f.node(fmt.Sprintf("a%d", i), fmt.Sprintf("203.0.113.%d", i), "", on, "public_ingress_verified_at=NULL")
	}
	f.node("b", "203.0.113.9", "", on, "")
	f.sync()
	f.want("203.0.113.9")
}

// manyRegions adds count enabled regions with one serving edge each (its IPv4, and an IPv6 when dual) and returns
// every region's IPv4.
func (f *wildcardFixture) manyRegions(count int, dual bool) (v4s []string) {
	for i := 1; i <= count; i++ {
		region := fmt.Sprintf("wc_r%02d_%s", i, f.stamp)
		f.exec(`INSERT INTO paperboat.operator_regions(id,display_name,enabled) VALUES($1,'Many',true)`, region)
		f.t.Cleanup(func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations i USING paperboat.control_tunnel_nodes n WHERE n.id=i.node_id AND n.region=$1`, region)
			f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
		})
		v4, v6 := fmt.Sprintf("203.0.113.%d", i), ""
		if dual {
			v6 = fmt.Sprintf("2001:db8::%d", i)
		}
		f.node(fmt.Sprintf("r%02d", i), v4, v6, region, "")
		v4s = append(v4s, v4)
	}
	return v4s
}

// As many regions as a name has room for, each with both kinds: every address is in the answer.
func TestEdgeWildcardFitsTheAddressLimitAndKeepsEveryRegion(t *testing.T) {
	f := newWildcardFixture(t)
	f.wildcard.maxNodes = tunnelcert.MaxDesiredAddressRecords
	v4s := f.manyRegions(tunnelcert.MaxDesiredAddressRecords, true)
	f.sync()
	got := f.published.calls[0].Addresses
	if len(got) != 2*tunnelcert.MaxDesiredAddressRecords {
		t.Fatalf("published %d addresses, want %d of each kind: %v", len(got), tunnelcert.MaxDesiredAddressRecords, got)
	}
	for _, v4 := range v4s {
		if !slices.Contains(got, v4) {
			t.Fatalf("region with %s dropped: %v", v4, got)
		}
	}
}

// Each kind has its own room, and a region whose first edge has only IPv4 keeps the IPv6 address of a later one.
func TestFitWildcardAnswerKeepsBothKindsOfEveryRegion(t *testing.T) {
	const limit = tunnelcert.MaxDesiredAddressRecords
	var nodes []wildcardNode
	add := func(id, region string, addresses ...string) {
		n := wildcardNode{addresses: addresses}
		n.id, n.region = id, region
		nodes = append(nodes, n)
	}
	add("a1", "a", "192.0.2.1")
	for i := range limit - 1 {
		add(fmt.Sprintf("b%d", i), "b", fmt.Sprintf("198.51.100.%d", i+1), fmt.Sprintf("2001:db8::%d", i+1))
	}
	add("b-last", "b", "198.51.100.200", "2001:db8::200")
	add("a2", "a", "192.0.2.2", "2001:db8:a::2")
	got, err := fitWildcardAnswer(nodes, 2*limit, limit)
	if err != nil {
		t.Fatal(err)
	}
	var v4, v6 int
	var all []string
	for _, n := range got {
		for _, address := range n.addresses {
			if all = append(all, address); strings.Contains(address, ":") {
				v6++
			} else {
				v4++
			}
		}
	}
	if v4 != limit || v6 != limit || !slices.Contains(all, "192.0.2.1") || !slices.Contains(all, "2001:db8:a::2") {
		t.Fatalf("%d IPv4 and %d IPv6 addresses, want %d of each with both of region a: %v", v4, v6, limit, all)
	}
}

// More regions than the node cap: nothing is published (the old records stay) rather than a region being dropped.
func TestEdgeWildcardCapNeverDropsARegion(t *testing.T) {
	f := newWildcardFixture(t)
	f.manyRegions(9, false)
	f.wildcard.maxNodes = 8
	if err := f.wildcard.Sync(context.Background()); err == nil {
		t.Fatal("nine regions published under a cap of eight")
	}
	if len(f.published.calls) != 0 {
		t.Fatalf("published with a region dropped: %+v", f.published.calls)
	}
}
