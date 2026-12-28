package runtimeattachment

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

var holderSessions atomic.Uint64

// manage makes the fixture's nodes managed (a live authority row in an enabled region), removed again before the fixture.
func (f *agentFixture) manage(t *testing.T, nodes ...string) {
	t.Helper()
	region := "holders_" + strings.ReplaceAll(f.prefix, "_", "-")
	f.exec(t, `INSERT INTO operator_regions(id,display_name,enabled) VALUES($1,'Holders test',true) ON CONFLICT DO NOTHING`, region)
	t.Cleanup(func() {
		for _, n := range nodes {
			_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM paperboat.selfhost_installations WHERE node_id=$1`, n)
		}
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM operator_regions WHERE id=$1`, region)
	})
	for _, n := range nodes {
		f.exec(t, `UPDATE paperboat.control_tunnel_nodes SET region=$2 WHERE id=$1`, n, region)
		f.exec(t, `INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','managed fixture','tunnel','global','global',$1,true)`, n)
	}
}

// carrier attaches the machine's runtime route on node (the second node of a route is the inactive one) and returns the carrier session;
// a non-empty hostname is the runtime route's public name in its admission.
func (f *agentFixture) carrier(t *testing.T, node, epoch string, active bool, hostname string) string {
	t.Helper()
	session := fmt.Sprintf("session_00000000-0000-4000-8000-%012d", holderSessions.Add(1)+uint64(time.Now().UnixNano()%1e9)*1000)
	name := ""
	if hostname != "" {
		name = `"hostname":"` + hostname + `",`
	}
	admission := fmt.Sprintf(`{%s"binding":{"tunnel_id":"t","connector_id":"c","config_generation":1},"config_content_hash":"sha256:%s","edge_endpoints":[]}`, name, strings.Repeat("a", 64))
	f.exec(t, `INSERT INTO runtime_carrier_attachments(route_id,machine_id,account_id,installation_generation,worker_generation,process_id,generation,edge_node_id,edge_process_epoch,public_identity_key,route_revision,session_id,lease_session_id,admission,expires_at,active,ready,agent_capabilities)
VALUES($1,$2,$3,1,1,'process_holders',1,$4,$5,$6,1,$7,$7,$8::jsonb,now()+interval '20 minutes',$9,true,ARRAY['endpoints','tunnel_endpoints']::text[])`, f.route, f.machine, f.account, node, epoch, f.key, session, admission, active)
	var valid bool
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,$3,false)`, f.route, node, epoch).Scan(&valid); err != nil || !valid {
		t.Fatalf("fixture carrier on %s is not valid (valid=%v err=%v)", node, valid, err)
	}
	return session
}

func dash(tag string) string { return strings.ReplaceAll(tag, "_", "-") }

func leaseHost(tag string, i int) string {
	return fmt.Sprintf("%s-%d.tunnel.example.test", dash(tag), i)
}

// temporary tunnels creates n tunnel endpoints named leaseHost(tag, 1..n) of the fixture's machine.
func (f *agentFixture) leases(t *testing.T, tag string, n int) {
	t.Helper()
	ids := `SELECT $1::text||'_'||g AS id, g FROM generate_series(1,$2::int) g`
	f.leaseRowsOf(t, f.machine, tag, n)
	f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) SELECT i.id,'tunnel',$3,$4,'team','persistent',i.id FROM (`+ids+`) i`, tag, n, f.account, f.machine)
	f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol) SELECT i.id,i.id,replace($1::text,'_','-')||'-'||i.g||'.tunnel.example.test','http' FROM (`+ids+`) i`, tag, n)
}

// leaseRowsOf creates n temporary tunnels of machine, tag_1 to tag_n on leaseHost(tag, 1..n), without endpoints.
func (f *agentFixture) leaseRowsOf(t *testing.T, machine, tag string, n int) {
	t.Helper()
	f.exec(t, `WITH i AS (SELECT $1::text||'_'||g AS id, replace($1::text,'_','-')||'-'||g AS label FROM generate_series(1,$2::int) g),
 made AS (INSERT INTO tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id)
  SELECT id,$3,label,'team','endpoint_'||overlay(overlay(gen_random_uuid()::text PLACING '4' FROM 15) PLACING '8' FROM 20),'https://'||label||'.tunnel.example.test',$4,$3 FROM i)
INSERT INTO tunnel_leases(tunnel_id,owner_machine_id,owner_session_id,owner_session_kind,lease_deadline) SELECT id,$4,'owner_session','foreground',now()+interval '10 minutes' FROM i`, tag, n, f.account, machine)
}

// serve assigns the temporary tunnels of tag to node, observed ready or not.
func (f *agentFixture) serve(t *testing.T, tag string, n int, node, epoch, session string, ready bool) {
	t.Helper()
	f.exec(t, `INSERT INTO endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at)
SELECT $1::text||'_'||g,$1::text||'_'||g,$3,$4,$5,1,$6,now() FROM generate_series(1,$2::int) g`, tag, n, node, epoch, session, ready)
}

// allHolders pages the whole snapshot the way an edge does, checking every page's bound.
func allHolders(t *testing.T, f *agentFixture, caller string, limit int) (map[string][]string, int) {
	t.Helper()
	out, page, pages := map[string][]string{}, "", 0
	for {
		holders, next, err := f.service.Holders(f.ctx, caller, page, limit)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		if limit != 0 && len(holders) > limit || len(holders) > nodemesh.MaxHolderPage {
			t.Fatalf("page of %d holders exceeds the limit %d", len(holders), limit)
		}
		for _, h := range holders {
			if _, dup := out[h.Name]; dup {
				t.Fatalf("key %q served twice", h.Name)
			}
			out[h.Name] = h.NodeIDs
		}
		if next == "" {
			return out, pages
		}
		if next <= page {
			t.Fatalf("cursor %q does not advance past %q", next, page)
		}
		page = next
	}
}

func TestHoldersOnlyManagedNodesAndValidCarriers(t *testing.T) {
	f := newAgentFixture(t, "holdmgd")
	f.manage(t, f.node) // the backup node stays unmanaged
	runtimeHost := f.machine + ".runtime.example.test"
	sessionA := f.carrier(t, f.node, "epoch_endpoint", true, runtimeHost)
	sessionB := f.carrier(t, f.backupNode, "epoch_backup", false, runtimeHost)
	f.leases(t, f.prefix+"_ok", 1)
	f.serve(t, f.prefix+"_ok", 1, f.node, "epoch_endpoint", sessionA, true)
	f.serve(t, f.prefix+"_ok", 1, f.backupNode, "epoch_backup", sessionB, true)
	f.leases(t, f.prefix+"_waiting", 1)
	f.serve(t, f.prefix+"_waiting", 1, f.node, "epoch_endpoint", sessionA, false)
	okHost := leaseHost(f.prefix+"_ok", 1)

	got, _ := allHolders(t, f, f.node, 0)
	want := map[string][]string{runtimeHost: {f.node}, okHost: {f.node}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("holders = %v, want %v: the unmanaged node never holds, a route its edge has not observed ready is not held", got, want)
	}
	// A caller that is not a managed node (a self-hosted edge) is told nothing, and so is an unknown one.
	for _, caller := range []string{f.backupNode, "no_such_node_" + f.prefix} {
		if got, _ := allHolders(t, f, caller, 0); len(got) != 0 {
			t.Fatalf("non-managed caller %s got %v", caller, got)
		}
	}
	// A machine that was revoked no longer has a valid carrier: its names go with it.
	f.exec(t, `UPDATE user_machines SET revoked_at=now() WHERE id=$1`, f.machine)
	if got, _ := allHolders(t, f, f.node, 0); len(got) != 0 {
		t.Fatalf("holders of a revoked machine's carrier = %v", got)
	}
	if _, _, err := f.service.Holders(f.ctx, f.node, "UPPER", 0); err == nil {
		t.Fatal("an invalid cursor was accepted")
	}
	if _, _, err := f.service.Holders(f.ctx, f.node, "", nodemesh.MaxHolderPage+1); err == nil {
		t.Fatal("a page over the bound was accepted")
	}
}

func TestHoldersMovedCarrierShowsNewNode(t *testing.T) {
	f := newAgentFixture(t, "holdmove")
	f.manage(t, f.node, f.backupNode)
	sessionA := f.carrier(t, f.node, "epoch_endpoint", true, "")
	f.leases(t, f.prefix+"_mv", 1)
	f.serve(t, f.prefix+"_mv", 1, f.node, "epoch_endpoint", sessionA, true)
	host := leaseHost(f.prefix+"_mv", 1)
	if got, _ := allHolders(t, f, f.backupNode, 0); fmt.Sprint(got) != fmt.Sprint(map[string][]string{host: {f.node}}) {
		t.Fatalf("before the move: %v", got)
	}
	// The old carrier stays for what is open on it, and is not where a new visitor goes.
	f.exec(t, `UPDATE runtime_carrier_attachments SET active=false,drain_until=now()+interval '1 hour' WHERE edge_node_id=$1`, f.node)
	sessionB := f.carrier(t, f.backupNode, "epoch_backup", true, "")
	f.serve(t, f.prefix+"_mv", 1, f.backupNode, "epoch_backup", sessionB, true)
	if got, _ := allHolders(t, f, f.node, 0); fmt.Sprint(got) != fmt.Sprint(map[string][]string{host: {f.backupNode}}) {
		t.Fatalf("after the move: %v, want the new node only", got)
	}
}

func TestHoldersCursorStableUnderInsert(t *testing.T) {
	f := newAgentFixture(t, "holdcur")
	f.manage(t, f.node)
	session := f.carrier(t, f.node, "epoch_endpoint", true, "")
	mid := f.prefix + "_b"
	f.leases(t, mid, 10)
	f.serve(t, mid, 10, f.node, "epoch_endpoint", session, true)
	var want []string
	for i := 1; i <= 10; i++ {
		want = append(want, leaseHost(mid, i))
	}
	sort.Strings(want)
	first, next, err := f.service.Holders(f.ctx, f.node, "", 4)
	if err != nil || len(first) != 4 || next != first[3].Name {
		t.Fatalf("first page %v next %q err %v", first, next, err)
	}
	// Names sorting before and after the cursor appear while the walk is in progress.
	for _, tag := range []string{f.prefix + "_a", f.prefix + "_z"} {
		f.leases(t, tag, 1)
		f.serve(t, tag, 1, f.node, "epoch_endpoint", session, true)
	}
	seen := []string{first[0].Name, first[1].Name, first[2].Name, first[3].Name}
	for page := next; page != ""; {
		var holders []nodemesh.Holder
		if holders, page, err = f.service.Holders(f.ctx, f.node, page, 4); err != nil {
			t.Fatal(err)
		}
		for _, h := range holders {
			seen = append(seen, h.Name)
		}
	}
	if !sort.StringsAreSorted(seen) || len(slices.Compact(slices.Clone(seen))) != len(seen) {
		t.Fatalf("walk is not one ascending pass: %v", seen)
	}
	for _, name := range want {
		if !slices.Contains(seen, name) {
			t.Fatalf("%s missed by the walk: %v", name, seen)
		}
	}
	if !slices.Contains(seen, leaseHost(f.prefix+"_z", 1)) || slices.Contains(seen, leaseHost(f.prefix+"_a", 1)) {
		t.Fatalf("a name inserted after the cursor must appear, one before it must not: %v", seen)
	}
}

func TestHoldersPagesAcrossMoreThan4096Names(t *testing.T) {
	f := newAgentFixture(t, "holdbig")
	f.manage(t, f.node, f.backupNode)
	sessionA := f.carrier(t, f.node, "epoch_endpoint", true, "")
	sessionB := f.carrier(t, f.backupNode, "epoch_backup", false, "")
	tag := f.prefix + "_big"
	f.leases(t, tag, 5000)
	f.serve(t, tag, 5000, f.node, "epoch_endpoint", sessionA, true)
	f.serve(t, tag, 5000, f.backupNode, "epoch_backup", sessionB, true)
	for _, table := range []string{"tunnel_leases", "endpoints", "endpoint_routes", "endpoint_edge_assignments"} {
		f.exec(t, "ANALYZE "+table) // the planner needs the sizes the bulk insert just made, as production's autovacuum gives it
	}
	first, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	_, _, err := f.service.Holders(first, f.node, "", nodemesh.MaxHolderPage)
	cancel()
	if err != nil {
		f.explain(t, keyPage(managedHolders), "", nodemesh.MaxHolderPage+1)
		f.explain(t, validHolders(managedHolders), "", "zzzz")
		t.Fatalf("first page: %v", err)
	}
	got, pages := allHolders(t, f, f.node, nodemesh.MaxHolderPage)
	if len(got) != 5000 || pages < 10 || pages > 11 {
		t.Fatalf("%d names in %d pages, want 5000 in 10 or 11", len(got), pages)
	}
	for i := 1; i <= 5000; i++ {
		nodes := got[leaseHost(tag, i)]
		if len(nodes) != 2 || !slices.Contains(nodes, f.node) || !slices.Contains(nodes, f.backupNode) {
			t.Fatalf("%s held by %v, want both nodes", leaseHost(tag, i), nodes)
		}
	}
}

// A public raw TCP route is held under its region and port, a TLS-passthrough route under its hostname and custom domains like any name, a private TCP route
// under nothing; the keys of both kinds come in one ascending order.
func TestHoldersIncludeTCPKeysAndPassthroughNames(t *testing.T) {
	f := newAgentFixture(t, "holdtcp")
	f.manage(t, f.node)
	session := f.carrier(t, f.node, "epoch_endpoint", true, "")
	tunnel, label := "tunnel_"+f.prefix, uuid.NewString()
	stable := label + ".tunnels.example.test"
	custom := "custom-" + f.prefix + ".example.test"
	f.exec(t, `INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'active','public',1,$3,$4,$5,$2)`,
		tunnel, f.account, "endpoint_"+label, "https://"+stable, f.machine)
	route := func(suffix, protocol, extra string) string {
		id := suffix + "_" + f.prefix
		f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,public_tcp_listener_id,public_tcp_port,preserve_host)
VALUES($1,$2,$3,5,$4,`+extra+`,'tcp','127.0.0.1:1','not_applicable',1,'active',$5,$5,now(),now(),`+map[string]string{"tcp": "'listener_'||$1,24022", "tls": "'listener_tls_443',443", "private_tcp": "NULL,NULL"}[protocol]+`,false)`, id, tunnel, suffix, protocol, f.account)
		return id
	}
	tcp := route("tcp", "tcp", `'managed','`+stable+`'`)
	tls := route("tls", "tls", `'managed','`+stable+`'`)
	private := route("priv", "private_tcp", `'catch_all',NULL`)
	f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, tunnel, f.account, f.machine)
	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(t, `INSERT INTO workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, f.account, ws+".example.test")
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,'exact',$1,$5,'none','not_applicable','ready','clear',$6)`, "domain_"+f.prefix, f.account, tunnel, tls, custom, "wsd_"+ws)
	for id, host := range map[string]string{tcp: stable, tls: stable, private: stable} {
		f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) SELECT $1,$2,$3,protocol,id FROM tunnel_routes WHERE id=$1`, id, tunnel, host)
		f.exec(t, `INSERT INTO endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($1,$2,$3,'epoch_endpoint',$4,1,true,now())`, id, tunnel, f.node, session)
	}
	holders, _, err := f.service.Holders(f.ctx, f.node, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range holders {
		names = append(names, h.Name)
		if len(h.NodeIDs) != 1 || h.NodeIDs[0] != f.node || h.Validate() != nil {
			t.Fatalf("holder %+v", h)
		}
	}
	var region string
	if err = f.database.SQL().QueryRowContext(f.ctx, `SELECT entry_region FROM tunnels WHERE id=$1`, tunnel).Scan(&region); err != nil {
		t.Fatal(err)
	}
	want := []string{nodemesh.TCPKey(nodemesh.EntryPort{Entry: region, Port: 24022}), custom, stable}
	sort.Strings(want) // key order is byte order, whatever the kind
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("keys %v, want %v: the tcp port key, the passthrough route's custom domain and its hostname, no key for the private route", names, want)
	}
	// The walk across both kinds is one ascending pass whatever the page size.
	got, _ := allHolders(t, f, f.node, 1)
	if len(got) != 3 {
		t.Fatalf("one key per page walk: %v", got)
	}
}

// A public TCP route is held under one port key by every edge of the machine's pair, and under the same key by the edge
// the machine moves to.
func TestTCPPortHeldByBothEdgesAndAfterAMove(t *testing.T) {
	f := newAgentFixture(t, "holdpair")
	f.manage(t, f.node, f.backupNode)
	sessions := map[string]string{f.node: f.carrier(t, f.node, "epoch_endpoint", true, ""), f.backupNode: f.carrier(t, f.backupNode, "epoch_backup", false, "")}
	tunnel, label := "tunnel_"+f.prefix, uuid.NewString()
	stable := label + ".tunnels.example.test"
	f.exec(t, `INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'active','public',1,$3,$4,$5,$2)`,
		tunnel, f.account, "endpoint_"+label, "https://"+stable, f.machine)
	f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,public_tcp_listener_id,public_tcp_port,preserve_host)
VALUES($1,$1,'db',5,'tcp','managed',$2,'tcp','127.0.0.1:1','not_applicable',1,'active',$3,$3,now(),now(),'listener_'||$1,24077,false)`, tunnel, stable, f.account)
	f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, tunnel, f.account, f.machine)
	f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) VALUES($1,$1,$2,'tcp',$1)`, tunnel, stable)
	for node, epoch := range map[string]string{f.node: "epoch_endpoint", f.backupNode: "epoch_backup"} {
		f.exec(t, `INSERT INTO endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($1,$1,$2,$3,$4,1,true,now())`, tunnel, node, epoch, sessions[node])
	}
	var region string
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT entry_region FROM tunnels WHERE id=$1`, tunnel).Scan(&region); err != nil {
		t.Fatal(err)
	}
	key := nodemesh.TCPKey(nodemesh.EntryPort{Entry: region, Port: 24077})
	got, _ := allHolders(t, f, f.node, 0)
	if nodes := got[key]; len(got) != 1 || len(nodes) != 2 || !slices.Contains(nodes, f.node) || !slices.Contains(nodes, f.backupNode) {
		t.Fatalf("holders = %v, want the port on both edges", got)
	}
	f.exec(t, `UPDATE runtime_carrier_attachments SET active=false,drain_until=now()+interval '1 hour' WHERE edge_node_id=$1`, f.node)
	f.exec(t, `UPDATE runtime_carrier_attachments SET active=true WHERE edge_node_id=$1`, f.backupNode)
	got, _ = allHolders(t, f, f.node, 0)
	if nodes := got[key]; len(got) != 1 || len(nodes) != 1 || nodes[0] != f.backupNode {
		t.Fatalf("after the move holders = %v, want the same port on the other edge", got)
	}
}

// TestWildcardHolderSeeded: a one-label wildcard custom domain and a one-label wildcard route are held under their *.suffix
// keys by the carrier's node, and the exact hostname beside them is held as before.
func TestWildcardHolderSeeded(t *testing.T) {
	f := newAgentFixture(t, "holdwild")
	f.manage(t, f.node)
	session := f.carrier(t, f.node, "epoch_endpoint", true, "")
	tunnel, label := "tunnel_"+f.prefix, uuid.NewString()
	stable := label + ".tunnels.example.test"
	dns := strings.ReplaceAll(f.prefix, "_", "-") // endpoint_routes.hostname allows no underscore
	domainSuffix := "wild-" + dns + ".example.test"
	routeSuffix := "routes-" + dns + ".example.test"
	f.exec(t, `INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'active','public',1,$3,$4,$5,$2)`,
		tunnel, f.account, "endpoint_"+label, "https://"+stable, f.machine)
	exact, wild := "exact_"+f.prefix, "wild_"+f.prefix
	f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,wildcard_suffix,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,public_tcp_listener_id,public_tcp_port,preserve_host)
VALUES($1,$2,$1,5,'http','managed',$3,NULL,'http','127.0.0.1:1','not_applicable',1,'active',$4,$4,now(),now(),NULL,NULL,false),
($5,$2,$5,5,'http','one_label_wildcard',NULL,$6,'http','127.0.0.1:1','not_applicable',1,'active',$4,$4,now(),now(),NULL,NULL,false)`, exact, tunnel, stable, f.account, wild, routeSuffix)
	f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, tunnel, f.account, f.machine)
	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(t, `INSERT INTO workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, f.account, ws+".example.test")
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,'one_label_wildcard',$1,$5,'none','not_applicable','ready','clear',$6)`, "domain_"+f.prefix, f.account, tunnel, exact, "*."+domainSuffix, "wsd_"+ws)
	// The wildcard route is held only for a verified domain of its own tunnel.
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,'one_label_wildcard',$1,$5,'none','not_applicable','ready','clear',$6)`, "domain_route_"+f.prefix, f.account, tunnel, wild, "*."+routeSuffix, "wsd_"+ws)
	// endpoint_routes.hostname is always a concrete name (endpoint_routes_hostname_check), so the wildcard route's own
	// endpoint hostname is a name under the suffix; the seed announces it as before, beside the wildcard key.
	app := "app." + routeSuffix
	for id, host := range map[string]string{exact: stable, wild: app} {
		f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) SELECT $1,$2,$3,protocol,id FROM tunnel_routes WHERE id=$1`, id, tunnel, host)
		f.exec(t, `INSERT INTO endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($1,$2,$3,'epoch_endpoint',$4,1,true,now())`, id, tunnel, f.node, session)
	}
	holders, _, err := f.service.Holders(f.ctx, f.node, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range holders {
		names = append(names, h.Name)
		if len(h.NodeIDs) != 1 || h.NodeIDs[0] != f.node || h.Validate() != nil {
			t.Fatalf("holder %+v", h)
		}
	}
	want := []string{stable, app, nodemesh.WildcardKey(domainSuffix), nodemesh.WildcardKey(routeSuffix)}
	sort.Strings(want)
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("keys %v, want %v: the exact hostnames, the wildcard custom domain and the wildcard route as *.suffix keys", names, want)
	}
}

// alias adds a custom domain to the temporary tunnel tunnelID, in the given certificate state.
func (f *agentFixture) alias(t *testing.T, domainID, tunnelID, hostname, matchType, certificateState string) {
	t.Helper()
	ws := strings.ReplaceAll(uuid.NewString(), "-", "")
	f.exec(t, `INSERT INTO workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, f.account, ws+".example.test")
	f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,created_by_actor_id,updated_by_actor_id)
SELECT $2,id,'default','http','managed',substr(stable_endpoint,9),'http','127.0.0.1:3000','not_applicable',account_id,account_id FROM tunnels WHERE id=$1 ON CONFLICT DO NOTHING`, tunnelID, testutil.LeasedTunnel{ID: tunnelID}.Route())
	f.exec(t, `UPDATE endpoint_routes SET tunnel_route_id=$2 WHERE id=$1`, tunnelID, testutil.LeasedTunnel{ID: tunnelID}.Route())
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_reference,certificate_state,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$6,$8,$3,$4,$1,$3,'managed','cert-'||$1,$5,'ready','clear',$7)`, domainID, f.account, hostname, matchType, certificateState, tunnelID, "wsd_"+ws, testutil.LeasedTunnel{ID: tunnelID}.Route())
}

// TestTemporaryTunnelDomainHolderSeeded: the custom domains of a temporary tunnel (exact and one-label wildcard) are held by the
// tunnel's carrier node exactly like its own hostname, also while their certificate is being issued; one of a tunnel whose
// route its edge has not observed ready, and one of an ended or expired tunnel are not: no edge serves those from the
// moment the lease ends or runs out, whether or not the worker has cleaned up.
func TestTemporaryTunnelDomainHolderSeeded(t *testing.T) {
	f := newAgentFixture(t, "holdalias")
	f.manage(t, f.node)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM tunnel_domains WHERE account_id=$1`, f.account)
	})
	session := f.carrier(t, f.node, "epoch_endpoint", true, "")
	dns := dash(f.prefix)
	ok, waiting, expired, ended := f.prefix+"_ok", f.prefix+"_waiting", f.prefix+"_expired", f.prefix+"_ended"
	for _, tag := range []string{ok, waiting, expired, ended} {
		f.leases(t, tag, 1)
		f.serve(t, tag, 1, f.node, "epoch_endpoint", session, tag != waiting)
	}
	f.exec(t, `UPDATE tunnel_leases SET lease_deadline=now()-interval '1 minute' WHERE tunnel_id=$1`, expired+"_1")
	exact, wild, pending := "app-"+dns+".example.test", "wild-"+dns+".example.test", "pending-"+dns+".example.test"
	f.alias(t, "exact_"+f.prefix, ok+"_1", exact, "exact", "ready")
	f.alias(t, "wild_"+f.prefix, ok+"_1", "*."+wild, "one_label_wildcard", "ready")
	f.alias(t, "pending_"+f.prefix, ok+"_1", pending, "exact", "issuing")
	f.alias(t, "waiting_"+f.prefix, waiting+"_1", "waiting-"+dns+".example.test", "exact", "ready")
	f.alias(t, "expired_"+f.prefix, expired+"_1", "expired-"+dns+".example.test", "exact", "ready")
	f.alias(t, "ended_"+f.prefix, ended+"_1", "ended-"+dns+".example.test", "exact", "ready")
	// As EndTunnelLeasesV1 does it: the lease keeps why, the tunnel is deleted.
	f.exec(t, `WITH ended AS (UPDATE tunnel_leases SET end_reason='stopped' WHERE tunnel_id=$1) UPDATE tunnels SET desired_state='deleted',deleted_at=now() WHERE id=$1`, ended+"_1")
	got, _ := allHolders(t, f, f.node, 0)
	want := map[string][]string{
		leaseHost(ok, 1): {f.node}, exact: {f.node}, nodemesh.WildcardKey(wild): {f.node}, pending: {f.node},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("holders = %v, want %v: domains of the live tunnel only", got, want)
	}
}

// TestWildcardDomainOnTLSRouteNotSeeded: a TLS-passthrough route serves its exact custom domains only (the pull's
// domain_bindings), so a wildcard domain attached to one is not announced as a *.suffix key.
func TestWildcardDomainOnTLSRouteNotSeeded(t *testing.T) {
	f := newAgentFixture(t, "holdtlswild")
	f.manage(t, f.node)
	session := f.carrier(t, f.node, "epoch_endpoint", true, "")
	tunnel, label := "tunnel_"+f.prefix, uuid.NewString()
	stable := label + ".tunnels.example.test"
	exactDomain, wildSuffix := "tls-"+f.prefix+".example.test", "wild-"+f.prefix+".example.test"
	f.exec(t, `INSERT INTO tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'active','public',1,$3,$4,$5,$2)`,
		tunnel, f.account, "endpoint_"+label, "https://"+stable, f.machine)
	route := "route_" + f.prefix
	f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,wildcard_suffix,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,public_tcp_listener_id,public_tcp_port,preserve_host)
VALUES($1,$2,$1,5,'tls','managed',$3,NULL,'tcp','127.0.0.1:1','not_applicable',1,'active',$4,$4,now(),now(),'listener_tls_443',443,false)`, route, tunnel, stable, f.account)
	f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, tunnel, f.account, f.machine)
	for id, domain := range map[string][2]string{"domain_exact_" + f.prefix: {exactDomain, "exact"}, "domain_wild_" + f.prefix: {"*." + wildSuffix, "one_label_wildcard"}} {
		ws := strings.ReplaceAll(uuid.NewString(), "-", "")
		f.exec(t, `INSERT INTO workspace_domains(id,account_id,hostname,challenge_reference,ownership_state,created_by_actor_id) VALUES($1,$2,$3,'x','verified',$2)`, "wsd_"+ws, f.account, ws+".example.test")
		f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id) VALUES($1,$2,$3,$4,$5,$6,$1,$5,'none','not_applicable','ready','clear',$7)`, id, f.account, tunnel, route, domain[0], domain[1], "wsd_"+ws)
	}
	f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) SELECT $1,$2,$3,protocol,id FROM tunnel_routes WHERE id=$1`, route, tunnel, stable)
	f.exec(t, `INSERT INTO endpoint_edge_assignments(route_id,endpoint_id,edge_node_id,edge_process_epoch,carrier_session_id,generation,observed_ready,observed_at) VALUES($1,$2,$3,'epoch_endpoint',$4,1,true,now())`, route, tunnel, f.node, session)
	holders, _, err := f.service.Holders(f.ctx, f.node, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, h := range holders {
		names = append(names, h.Name)
	}
	want := []string{stable, exactDomain}
	sort.Strings(want)
	if fmt.Sprint(names) != fmt.Sprint(want) {
		t.Fatalf("keys %v, want %v: the exact hostname and exact domain, and no *.suffix key for a wildcard domain on a TLS route", names, want)
	}
}

// explain logs the executed plan of one holder query (a failing page names where its time went).
func (f *agentFixture) explain(t *testing.T, query string, args ...any) {
	t.Helper()
	tx, err := f.database.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(f.ctx, `SET LOCAL statement_timeout='120s'`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(f.ctx, "EXPLAIN (ANALYZE, BUFFERS) "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		t.Log(line)
	}
}
