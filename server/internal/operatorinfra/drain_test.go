package operatorinfra

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
	"github.com/pinksaucepasta/paperboat/shared/paging"
)

// drainFixture adds a managed edge node in a new region and gives it one machine holding a live carrier.
func drainFixture(t *testing.T) (s *Service, store *db.DB, admin string, node Node, machine string) {
	t.Helper()
	store = infraTestDB(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	admin = "infra_admin_" + x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,status,role) VALUES($1,$1||'@test.invalid','unused test login','active','admin')`, admin)
	s = NewService(store, "operator-infrastructure-test-key-32-bytes")
	region, err := s.MutateRegion(ctx, admin, "region-create-"+x, RegionMutation{Action: "create", ID: "region_" + x, DisplayName: "Test region", Reason: "case:test"})
	if err != nil {
		t.Fatal(err)
	}
	nodeID := "managed_" + x
	addManagedNode(t, store, "operator-infrastructure-test-key-32-bytes", nodeID, region.ID, "managed:"+region.ID, "zone-a", "edge.example.test", []string{"edge"}, []string{"http3"})
	page, err := s.ListNodes(ctx, admin, region.ID, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("read managed node %+v %v", page, err)
	}
	user, env, route := "drain_user_"+x, "drain_env_"+x, "drain_route_"+x
	machine = "drain_m_" + x
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, env, user)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation,public_identity_key) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1,rpad($1,40,'k'))`, machine, user, env)
	exec(`INSERT INTO paperboat.control_routes(id,environment_id,kind,public_host,target_host,target_port) VALUES($1,$2,'runtime_https_wss',$1||'.runtime.example.test','127.0.0.1',38080)`, route, env)
	exec(`INSERT INTO paperboat.runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,active) SELECT $1,m.id,m.user_id,1,1,'process',1,$2,'epoch',m.public_identity_key,1,'session_'||gen_random_uuid(),'session_'||gen_random_uuid(),'{}',now()+interval '1 hour',true FROM paperboat.user_machines m WHERE m.id=$3`, route, nodeID, machine)
	t.Cleanup(func() {
		bg := context.Background()
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.user_machines WHERE id=$1`, machine)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.control_environments WHERE id=$1`, env)
		store.SQL().ExecContext(bg, `DELETE FROM paperboat.users WHERE id=$1`, user)
	})
	return s, store, admin, page.Items[0], machine
}

func topicGenerations(t *testing.T, store *db.DB, machine string) int {
	t.Helper()
	var n int
	if err := store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='tunnels'`, machine).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOperatorNodeListShowsCarriers(t *testing.T) {
	s, store, admin, node, _ := drainFixture(t)
	ctx := context.Background()
	page, err := s.ListNodes(ctx, admin, node.RegionID, "", 10)
	if err != nil || len(page.Items) != 1 || page.Items[0].Carriers != 1 {
		t.Fatalf("listed carriers: %+v err=%v", page.Items, err)
	}
	if item := page.Items[0]; item.LoadPercent != nil || item.InRotation != nil || item.IngressVerified {
		t.Fatalf("a node that reported nothing shows load %v in_rotation %v ingress_verified %v", item.LoadPercent, item.InRotation, item.IngressVerified)
	}
	for _, query := range []string{
		`INSERT INTO paperboat.node_capacity(node_id,role,process_epoch,cpu_sustained_percent,reported_at) VALUES($1,'edge','epoch',42,now())`,
		`INSERT INTO paperboat.node_load_out(node_id,out_for_load) VALUES($1,true)`,
		`UPDATE paperboat.control_tunnel_nodes SET public_ingress_verified_at=now() WHERE id=$1`,
	} {
		if _, err = store.SQL().ExecContext(ctx, query, node.ID); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.node_capacity WHERE node_id=$1`, node.ID)
	})
	page, err = s.ListNodes(ctx, admin, node.RegionID, "", 10)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("listed: %+v err=%v", page.Items, err)
	}
	if item := page.Items[0]; item.LoadPercent == nil || *item.LoadPercent != 42 || item.InRotation == nil || *item.InRotation || !item.IngressVerified {
		t.Fatalf("load %v in_rotation %v ingress_verified %v, want 42, false, true", item.LoadPercent, item.InRotation, item.IngressVerified)
	}
	drained, err := s.MutateNode(ctx, admin, "drain-"+node.ID, NodeMutation{Action: "drain", NodeID: node.ID, Revision: node.Revision, Reason: "case:test"})
	if err != nil || drained.Node.Carriers != 1 || drained.Node.State != "draining" {
		t.Fatalf("a drained node keeps its carriers until they end: %+v err=%v", drained.Node, err)
	}
}

func TestOperatorDrainMoveWakesAttachedMachines(t *testing.T) {
	s, store, admin, node, machine := drainFixture(t)
	ctx := context.Background()
	if topicGenerations(t, store, machine) != 0 {
		t.Fatal("machine woke before any drain")
	}
	// A plain drain wakes nobody: existing connections finish and the machine looks again when its attachment expires.
	drained, err := s.MutateNode(ctx, admin, "drain-"+node.ID, NodeMutation{Action: "drain", NodeID: node.ID, Revision: node.Revision, Reason: "case:test"})
	if err != nil || topicGenerations(t, store, machine) != 0 {
		t.Fatalf("plain drain woke the machine: %v", err)
	}
	moved, err := s.MutateNode(ctx, admin, "drain-move-"+node.ID, NodeMutation{Action: "drain-move", NodeID: node.ID, Revision: drained.Node.Revision, Reason: "case:test"})
	if err != nil || moved.Node.State != "draining" || moved.Node.Ready {
		t.Fatalf("drain-move: %+v err=%v", moved.Node, err)
	}
	if got := topicGenerations(t, store, machine); got != 1 {
		t.Fatalf("drain and move woke the machine on %d topics, want tunnels", got)
	}
	var woke, rewoke int
	sumGenerations := `SELECT sum(generation) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='tunnels'`
	if err = store.SQL().QueryRowContext(ctx, sumGenerations, machine).Scan(&woke); err != nil {
		t.Fatal(err)
	}
	// A replay of the same key answers the stored result and wakes nobody again.
	replay, err := s.MutateNode(ctx, admin, "drain-move-"+node.ID, NodeMutation{Action: "drain-move", NodeID: node.ID, Revision: drained.Node.Revision, Reason: "case:test"})
	if err != nil || replay.Node.Revision != moved.Node.Revision {
		t.Fatalf("replay: %+v err=%v", replay.Node, err)
	}
	if err = store.SQL().QueryRowContext(ctx, sumGenerations, machine).Scan(&rewoke); err != nil || rewoke != woke {
		t.Fatalf("replayed drain-move woke the machine again: generations %d -> %d err=%v", woke, rewoke, err)
	}
	var secs float64
	if err = store.SQL().QueryRowContext(ctx, `SELECT extract(epoch from drain_deadline-now()) FROM paperboat.control_tunnel_nodes WHERE id=$1`, node.ID).Scan(&secs); err != nil || secs > 91 || secs < 60 {
		t.Fatalf("the deadline did not shorten to the move grace: %v s err=%v", secs, err)
	}
	var audits int
	if err = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.audit_events WHERE event_type='node.emptied' AND resource_id=$1`, node.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("drain-move audit rows=%d err=%v", audits, err)
	}
	if _, err = store.SQL().ExecContext(ctx, `INSERT INTO paperboat.control_usage_verification_keys(key_id,edge_node_id,public_key,not_before,expires_at) VALUES($1,$2,sha256('usage'),now(),now()+interval '1 day')`, "key_"+node.ID, node.ID); err != nil {
		t.Fatal(err)
	}
	// Drain and move of a retired node is refused.
	retired, err := s.MutateNode(ctx, admin, "retire-"+node.ID, NodeMutation{Action: "retire", NodeID: node.ID, Revision: moved.Node.Revision, Reason: "case:test"})
	if err != nil || retired.Node.State != "retired" {
		t.Fatalf("retire: %+v err=%v", retired.Node, err)
	}
	if _, err = s.MutateNode(ctx, admin, "drain-move-again-"+node.ID, NodeMutation{Action: "drain-move", NodeID: node.ID, Revision: retired.Node.Revision, Reason: "case:test"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("drain-move of a retired node: %v", err)
	}
	var revoked bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT revoked_at IS NOT NULL FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1`, node.ID).Scan(&revoked); err != nil || !revoked {
		t.Fatalf("a removed node's usage key is still active: %v", err)
	}
}

// Draining or retiring an enabled region's last serving edge is refused: the wildcard names would drop the region.
func TestOperatorDrainRefusesARegionsLastServingEdge(t *testing.T) {
	s, store, admin, node, _ := drainFixture(t)
	ctx := context.Background()
	serve := func(id string) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour',public_ingress_ipv4='203.0.113.7',public_ingress_verified_at=now() WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	serve(node.ID)
	for _, action := range []string{"drain", "drain-move", "retire"} {
		if _, err := s.MutateNode(ctx, admin, action+"-last-"+node.ID, NodeMutation{Action: action, NodeID: node.ID, Revision: node.Revision, Reason: "case:test"}); !errors.Is(err, nodedrain.ErrLastServingEdge) {
			t.Fatalf("%s of the last serving edge: %v", action, err)
		}
	}
	second := node.ID + "_b"
	addManagedNode(t, store, "operator-infrastructure-test-key-32-bytes", second, node.RegionID, "managed:"+node.RegionID, "zone-b", "edge-b.example.test", []string{"edge"}, []string{"http3"})
	serve(second)
	drained, err := s.MutateNode(ctx, admin, "drain-with-replacement-"+node.ID, NodeMutation{Action: "drain", NodeID: node.ID, Revision: node.Revision, Reason: "case:test"})
	if err != nil {
		t.Fatalf("drain with another serving edge in the region: %v", err)
	}
	// A role that is switched off comes back with its switch, not by putting its node back.
	server := "srv_" + node.ID
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address,runs_tunnels) VALUES($1,'global','global','off-'||left(md5($1),8),'off',$2,'203.0.113.7',false)`, server, node.RegionID)
	t.Cleanup(func() { exec(`DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`, server) })
	exec(`UPDATE paperboat.selfhost_installations SET server_id=$2 WHERE node_id=$1`, node.ID, server)
	resume := func(key string) error {
		_, err := s.MutateNode(ctx, admin, key+node.ID, NodeMutation{Action: "resume", NodeID: node.ID, Revision: drained.Node.Revision, Reason: "case:test"})
		return err
	}
	if err = resume("resume-off-"); !errors.Is(err, ErrConflict) {
		t.Fatalf("a switched-off role was put back: %v", err)
	}
	exec(`UPDATE paperboat.selfhost_servers SET runs_tunnels=true WHERE server_id=$1`, server)
	if err = resume("resume-on-"); err != nil {
		t.Fatalf("put back: %v", err)
	}
}

func serving(t *testing.T, store *db.DB, node string) bool {
	t.Helper()
	var in bool
	if err := store.SQL().QueryRowContext(context.Background(), `SELECT $1 IN (SELECT id FROM `+edgeset.ServingNodes+` s)`, node).Scan(&in); err != nil {
		t.Fatal(err)
	}
	return in
}

// A new node that comes up ready is verified and serves without anyone pressing verify-ingress; a failed probe
// backs off instead of being retried every tick.
func TestManagedIngressIsVerifiedAutomatically(t *testing.T) {
	s, store, _, node, _ := drainFixture(t)
	ctx := context.Background()
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour' WHERE id=$1`, node.ID); err != nil {
		t.Fatal(err)
	}
	probes := 0
	fail := true
	s.probeIngress = func(context.Context, string, []string, string, string, []byte) (any, any, error) {
		probes++
		assertNoOpenTx(t, store)
		if fail {
			return nil, nil, errors.New("not reachable yet")
		}
		return "203.0.113.7", nil, nil
	}
	if err := s.ReconcileIngress(ctx); err != nil || serving(t, store, node.ID) {
		t.Fatalf("a failed probe verified the node (err=%v)", err)
	}
	fail = false
	if err := s.ReconcileIngress(ctx); err != nil || probes != 1 {
		t.Fatalf("retried before the backoff: %d probes err=%v", probes, err)
	}
	s.ingressRetries[node.ID] = ingressRetry{failures: 1} // the backoff has passed
	if err := s.ReconcileIngress(ctx); err != nil || !serving(t, store, node.ID) {
		t.Fatalf("the node is not serving after an automatic verification: err=%v probes=%d", err, probes)
	}
}

// assertNoOpenTx fails when any backend of this database sits in a transaction: slow I/O must run outside one.
func assertNoOpenTx(t *testing.T, store *db.DB) {
	t.Helper()
	var n int
	if err := store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND state LIKE 'idle in transaction%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d transactions are open during the probe", n)
	}
}

// A drain and a resume built on the same read race: exactly one wins, and the loser cannot undo it later.
func TestOperatorNodeActionsCompareAndSet(t *testing.T) {
	s, _, admin, node, _ := drainFixture(t)
	ctx := context.Background()
	errs := make(chan error, 2)
	for _, action := range []string{"drain", "resume"} {
		go func() {
			_, err := s.MutateNode(ctx, admin, "race-"+action+"-"+node.ID, NodeMutation{Action: action, NodeID: node.ID, Revision: node.Revision, Reason: "case:test"})
			errs <- err
		}()
	}
	wins := 0
	for range 2 {
		if err := <-errs; err == nil {
			wins++
		} else if !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d of two racing actions on one revision applied", wins)
	}
	drained, err := s.MutateNode(ctx, admin, "drain-after-race-"+node.ID, NodeMutation{Action: "drain", NodeID: node.ID, Revision: node.Revision + 1, Reason: "case:test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.MutateNode(ctx, admin, "stale-resume-"+node.ID, NodeMutation{Action: "resume", NodeID: node.ID, Revision: node.Revision + 1, Reason: "case:test"}); !errors.Is(err, ErrConflict) {
		t.Fatal("stale resume undid a newer drain", err)
	}
	if drained.Node.Revision != node.Revision+2 || drained.Node.State != "draining" {
		t.Fatalf("drain result %+v", drained.Node)
	}
}

// Disabling a region through the operator action moves every workspace on it to the remaining edges and wakes each
// machine once; a replay of the same key moves nothing and wakes nobody (production 2026-11-21).
func TestOperatorRegionDisableMovesWorkspacesAndWakesOnce(t *testing.T) {
	s, store, admin, node, machine := drainFixture(t)
	ctx := context.Background()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	x := fmt.Sprint(time.Now().UnixNano())
	var user string
	if err := store.SQL().QueryRowContext(ctx, `SELECT user_id FROM paperboat.user_machines WHERE id=$1`, machine).Scan(&user); err != nil {
		t.Fatal(err)
	}
	// Two serving edges elsewhere; every other edge is out so placement is deterministic.
	var benched []string
	if err := store.Pool().QueryRow(ctx, `WITH u AS (UPDATE paperboat.control_tunnel_nodes SET ready=false WHERE roles @> ARRAY['edge'] AND ready AND id NOT LIKE $1 RETURNING id) SELECT coalesce(array_agg(id),'{}') FROM u`, "regionmove_%"+x).Scan(&benched); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Pool().Exec(context.Background(), `UPDATE paperboat.control_tunnel_nodes SET ready=true WHERE id=ANY($1)`, benched)
	})
	var others []string
	for _, name := range []string{"a", "b"} {
		id := "regionmove_" + name + "_" + x
		exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem,tls_spki_sha256,public_ingress_verified_at) VALUES($1,'default','1.0','epoch','ready',true,now(),'region_'||$1,$1,ARRAY['edge'],ARRAY['http3','http2'],0,now(),now()+interval '1 hour','edge.example.test',27443,27444,'sha256:' || repeat('ab',32),'pem',decode(repeat('ab',32),'hex'),now())`, id)
		t.Cleanup(func() {
			store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id)
		})
		others = append(others, "region_"+id)
	}
	exec(`INSERT INTO paperboat.workspace_edge_sets(scope_kind,scope_id,mode,regions,assigned_at) VALUES('account',$1,'managed-only',ARRAY[$2,$3],now())`, user, node.RegionID, others[0])
	t.Cleanup(func() {
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`, user)
		store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.workspace_edge_wakes WHERE scope_id=$1`, user)
	})
	sum := func() int {
		var n int
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='tunnels'`, machine).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := sum()
	var revision int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT revision FROM paperboat.operator_regions WHERE id=$1`, node.RegionID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	disable := RegionMutation{Action: "disable", ID: node.RegionID, Reason: "case:test", Revision: revision}
	if _, err := s.MutateRegion(ctx, admin, "region-disable-"+x, disable); err != nil {
		t.Fatal(err)
	}
	var regions []string
	if err := store.Pool().QueryRow(ctx, `SELECT regions FROM paperboat.workspace_edge_sets WHERE scope_kind='account' AND scope_id=$1`, user).Scan(&regions); err != nil {
		t.Fatal(err)
	}
	if len(regions) != 2 || slices.Contains(regions, node.RegionID) || !slices.Contains(regions, others[0]) || !slices.Contains(regions, others[1]) {
		t.Fatalf("pair after disable = %v, want %v", regions, others)
	}
	if got := sum(); got != before+1 {
		t.Fatalf("disable woke the machine %d -> %d, want one notice", before, got)
	}
	if _, err := s.MutateRegion(ctx, admin, "region-disable-"+x, disable); err != nil || sum() != before+1 {
		t.Fatalf("replayed disable: err=%v wakes %d, want no second notice", err, sum())
	}
}

// Only the IPv6 path of an edge breaks: its address leaves the public names after three failed checks, the edge keeps
// serving on IPv4, and the address returns after five good ones. A single failure changes nothing.
func TestBrokenIPv6PathLeavesAndReturnsAlone(t *testing.T) {
	s, store, _, node, _ := drainFixture(t)
	ctx := context.Background()
	const v4, v6 = "93.184.216.35", "2606:4700::41"
	for _, query := range []string{
		`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour',public_ingress_ipv4='` + v4 + `',public_ingress_verified_at=now() WHERE id=$1`,
		`UPDATE paperboat.selfhost_installations SET endpoint_addresses=ARRAY['` + v6 + `','` + v4 + `'] WHERE node_id=$1`,
	} {
		if _, err := store.SQL().ExecContext(ctx, query, node.ID); err != nil {
			t.Fatal(err)
		}
	}
	broken := false
	s.probeIngress = func(_ context.Context, _ string, addresses []string, probed, _ string, _ []byte) (any, any, error) {
		assertNoOpenTx(t, store)
		if probed == node.ID && (len(addresses) != 1 || addresses[0] != v6) {
			t.Errorf("probed %v, want only the IPv6 address", addresses)
		}
		if broken {
			return nil, nil, errors.New("no route to host")
		}
		return nil, v6, nil
	}
	check := func(times int, want string) {
		t.Helper()
		for range times {
			if err := s.ReconcileIngressIPv6(ctx); err != nil {
				t.Fatal(err)
			}
		}
		var got4, got6 string
		if err := store.SQL().QueryRowContext(ctx, `SELECT host(public_ingress_ipv4),coalesce(host(public_ingress_ipv6),'') FROM paperboat.control_tunnel_nodes WHERE id=$1`, node.ID).Scan(&got4, &got6); err != nil {
			t.Fatal(err)
		}
		if got4 != v4 || got6 != want || !serving(t, store, node.ID) {
			t.Fatalf("after %d checks (broken=%v): %s and %q, want %q", times, broken, got4, got6, want)
		}
	}
	check(4, "")
	check(1, v6) // an edge verified before its IPv6 name existed gets its address
	broken = true
	check(2, v6)
	broken = false
	check(1, v6) // the count starts again
	broken = true
	check(2, v6)
	check(1, "")
	broken = false
	check(4, "")
	check(1, v6)
}

// Only an active admin takes a node out of service or puts it back.
func TestOnlyAnActiveAdminDrainsOrResumesANode(t *testing.T) {
	s, store, admin, node, _ := drainFixture(t)
	ctx := context.Background()
	for _, change := range []string{`role='operations'`, `role='support'`, `role='billing'`, `role='admin',status='disabled'`} {
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.operator_accounts SET `+change+` WHERE id=$1`, admin); err != nil {
			t.Fatal(err)
		}
		for _, action := range []string{"drain", "drain-move", "resume", "retire"} {
			_, err := s.MutateNode(ctx, admin, action+"-refused-"+node.ID, NodeMutation{Action: action, NodeID: node.ID, Revision: node.Revision, Reason: "case:test"})
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("%s with %s: %v", action, change, err)
			}
		}
	}
	var state string
	if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.control_tunnel_nodes WHERE id=$1`, node.ID).Scan(&state); err != nil || state != node.State {
		t.Fatalf("a refused action changed the node: %s %v", state, err)
	}
}

// A node that is no longer heard from, or whose registration ran out, is never shown as ready.
func TestStaleNodeIsNeverShownReady(t *testing.T) {
	s, store, admin, node, _ := drainFixture(t)
	ctx := context.Background()
	for _, c := range []struct {
		heartbeat, expires string
		ready              bool
	}{
		{"now()", "now()+interval '1 hour'", true},
		{"now()-interval '1 hour'", "now()+interval '1 hour'", false},
		{"now()", "now()-interval '1 second'", false},
	} {
		if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=`+c.heartbeat+`,registry_expires_at=`+c.expires+` WHERE id=$1`, node.ID); err != nil {
			t.Fatal(err)
		}
		nodes, err := s.ListNodes(ctx, admin, node.RegionID, "", 10)
		if err != nil || len(nodes.Items) != 1 || nodes.Items[0].Ready != c.ready {
			t.Fatalf("heartbeat %s, expires %s: %+v %v", c.heartbeat, c.expires, nodes.Items, err)
		}
		// The list starts just before this test's region.
		before := paging.List{Name: "admin-regions"}.Cursor(node.RegionID[:len(node.RegionID)-1])
		regions, err := s.ListRegions(ctx, admin, before, 100)
		if err != nil {
			t.Fatal(err)
		}
		at := slices.IndexFunc(regions.Items, func(r Region) bool { return r.ID == node.RegionID })
		if at < 0 || (regions.Items[at].Down == 0) != c.ready {
			t.Fatalf("heartbeat %s, expires %s: regions %+v", c.heartbeat, c.expires, regions.Items)
		}
	}
}
