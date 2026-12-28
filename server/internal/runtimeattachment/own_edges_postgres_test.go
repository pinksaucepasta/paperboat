package runtimeattachment

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/edgeset"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// own puts nodes in the account's pool of own edges, regions the pair. A node that is another account's already is shared with this one.
func (f *agentFixture) own(t *testing.T, regions []string, nodes ...string) {
	t.Helper()
	f.ownOf(t, "account", f.account, regions, nodes...)
}

// ownOf is own for the workspace of this kind and id.
func (f *agentFixture) ownOf(t *testing.T, kind, id string, regions []string, nodes ...string) {
	t.Helper()
	for _, n := range nodes {
		f.exec(t, `UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=sha256(convert_to(id,'UTF8')),public_ingress_ipv4='192.0.2.10',public_ingress_verified_at=now(),carrier_server_spki_sha256='sha256:'||encode(sha256(convert_to(id,'UTF8')),'hex') WHERE id=$1`, n)
		f.exec(t, `INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) SELECT $1,$3,$2,'n','n',region,'192.0.2.10' FROM paperboat.control_tunnel_nodes WHERE id=$1 ON CONFLICT DO NOTHING`, n, id, kind)
		f.exec(t, `INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug) SELECT server_id,$3,$2,region,'n' FROM paperboat.selfhost_servers WHERE server_id=$1 AND scope_id<>$2`, n, id, kind)
		f.exec(t, `INSERT INTO paperboat.selfhost_installations(id,node_id,server_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','own fixture','tunnel',$3,$2,$1,true) ON CONFLICT DO NOTHING`, n, id, kind)
	}
	f.exec(t, `INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES($3,$1,'tunnel','self-hosted-only',$2)`, id, nodes, kind)
	f.exec(t, `INSERT INTO paperboat.workspace_edge_sets(scope_kind,scope_id,mode,regions) VALUES($3,$1,'self-hosted-only',$2)`, id, regions, kind)
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM paperboat.endpoints WHERE account_id=$1`, `DELETE FROM paperboat.tunnel_routes WHERE tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`,
			`DELETE FROM paperboat.tunnels WHERE account_id=$1`, `DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:'||$1`, `DELETE FROM paperboat.runtime_carrier_attachments WHERE account_id=$1`} {
			if _, err := f.database.SQL().ExecContext(f.ctx, query, f.account); err != nil {
				t.Error(err)
			}
		}
		for _, query := range []string{`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, `DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`} {
			if _, err := f.database.SQL().ExecContext(f.ctx, query, id); err != nil {
				t.Error(err)
			}
		}
		for _, n := range nodes {
			for _, query := range []string{`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, `DELETE FROM paperboat.selfhost_servers WHERE server_id=$1`} {
				if _, err := f.database.SQL().ExecContext(f.ctx, query, n); err != nil {
					t.Error(err)
				}
			}
		}
	})
}

func (f *agentFixture) text(t *testing.T, query string, args ...any) (out string) {
	t.Helper()
	if err := f.database.SQL().QueryRowContext(f.ctx, query, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return out
}

// An own edge hears of the edges and names of the workspaces it serves and of nothing else: not of another workspace's edges or names,
// not of Paperboat's, and of a shared edge only for the workspace both have. Anna has four edges, one of
// them given to Ben too; Ben has one of his own. Every name comes with the mark a forward is checked against.
func TestOwnEdgesHearOnlyOfTheirWorkspaces(t *testing.T) {
	anna, ben := &regionFixture{agentFixture: newAgentFixture(t, "ownanna")}, newAgentFixture(t, "ownben")
	third, shared, managed := anna.addNode(t, "third", "third-region"), anna.addNode(t, "shared", "first-region"), anna.addNode(t, "managed", "first-region")
	t.Cleanup(func() {
		_, _ = anna.database.SQL().ExecContext(anna.ctx, `DELETE FROM runtime_carrier_attachments WHERE machine_id IN ($1,$2)`, anna.machine, ben.machine)
		_, _ = anna.database.SQL().ExecContext(anna.ctx, `DELETE FROM control_tunnel_nodes WHERE id LIKE $1`, anna.prefix+"_x%")
	})
	anna.manage(t, managed)
	anna.own(t, []string{"first-region", "second-region"}, anna.node, anna.backupNode, third, shared)
	ben.own(t, []string{"first-region"}, ben.node, shared)

	annaMark, benMark := anna.text(t, `SELECT paperboat.own_workspace_label_v1('account',$1)`, anna.account), anna.text(t, `SELECT paperboat.own_workspace_label_v1('account',$1)`, ben.account)

	// peers
	edges := controlplane.NewEdgeService(anna.database, "unused")
	peers := func(node string) string {
		t.Helper()
		got, err := edges.EdgePeers(t.Context(), node, anna.text(t, `SELECT process_epoch FROM control_tunnel_nodes WHERE id=$1`, node))
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range got.Peers {
			out = append(out, fmt.Sprint(p.NodeID, " ", p.Region == got.Region, " ", p.Workspaces))
		}
		slices.Sort(out)
		return strings.Join(out, "\n")
	}
	list := func(lines ...string) string { slices.Sort(lines); return strings.Join(lines, "\n") }
	peer := func(node string, near bool, workspaces ...string) string {
		return fmt.Sprint(node, " ", near, " ", workspaces)
	}
	for node, want := range map[string]string{
		third:     list(peer(anna.node, false, annaMark), peer(anna.backupNode, false, annaMark), peer(shared, false, annaMark)),
		anna.node: list(peer(third, false, annaMark), peer(anna.backupNode, false, annaMark), peer(shared, true, annaMark)),
		ben.node:  list(peer(shared, true, benMark)),
		shared:    list(peer(anna.node, true, annaMark), peer(anna.backupNode, false, annaMark), peer(third, false, annaMark), peer(ben.node, true, benMark)),
		managed:   "",
	} {
		if got := peers(node); got != want {
			t.Errorf("peers of %s:\n%s\nwant\n%s", node, got, want)
		}
	}

	// names: Anna's web and TCP tunnels are on two of her edges, Ben's web tunnel on the shared one
	web, benWeb, tcp := anna.prefix+"_web", ben.prefix+"_web", anna.prefix+"_tcp"
	anna.leases(t, web, 1)
	ben.leases(t, benWeb, 1)
	for _, region := range []string{"first-region", "second-region"} {
		testutil.OwnRegionDomain(t, anna.database.SQL(), anna.account, "", region)
	}
	const port = 24731
	anna.exec(t, `INSERT INTO tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,'tcp','public','endpoint_'||overlay(overlay(gen_random_uuid()::text PLACING '4' FROM 15) PLACING '8' FROM 20),'https://'||replace($1,'_','-')||'.tunnel.example.test',$3,$2)`, tcp, anna.account, anna.machine)
	anna.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('rte_'||$1,$1,'default','tcp','managed',replace($1,'_','-')||'.tunnel.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, tcp, anna.account, port)
	anna.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1||'_1','tunnel',$2,$3,'public','persistent',$1)`, tcp, anna.account, anna.machine)
	anna.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) VALUES($1||'_1',$1||'_1',replace($1,'_','-')||'.tunnel.example.test','tcp','rte_'||$1)`, tcp)
	for _, on := range []struct {
		node, epoch string
		active      bool
	}{{anna.node, "epoch_endpoint", true}, {anna.backupNode, "epoch_backup", false}} {
		session := anna.carrier(t, on.node, on.epoch, on.active, "")
		anna.serve(t, web, 1, on.node, on.epoch, session, true)
		anna.serve(t, tcp, 1, on.node, on.epoch, session, true)
	}
	ben.serve(t, benWeb, 1, shared, "epoch_shared", ben.carrier(t, shared, "epoch_shared", true, ""), true)

	region := anna.text(t, `SELECT entry_region FROM tunnels WHERE id=$1`, tcp)
	entry := anna.text(t, `SELECT paperboat.edge_entry_v1($1,$2,NULL,$3)`, anna.node, anna.account, region)
	tcpKey := nodemesh.TCPKey(nodemesh.EntryPort{Entry: entry, Port: port})
	both := []string{anna.node, anna.backupNode}
	slices.Sort(both)
	annasWeb, annasTCP := fmt.Sprint(leaseHost(web, 1), " ", both, " ", annaMark), fmt.Sprint(tcpKey, " ", both, " ", annaMark)
	bensWeb := fmt.Sprint(leaseHost(benWeb, 1), " ", []string{shared}, " ", benMark)
	for node, want := range map[string]string{third: list(annasWeb, annasTCP), anna.node: list(annasWeb, annasTCP), ben.node: bensWeb, shared: list(annasWeb, annasTCP, bensWeb)} {
		holders, _, err := anna.service.Holders(anna.ctx, node, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, h := range holders {
			got = append(got, fmt.Sprint(h.Name, " ", h.NodeIDs, " ", h.Workspace))
		}
		if list(got...) != want {
			t.Errorf("names told to %s:\n%s\nwant\n%s", node, list(got...), want)
		}
	}
	holders, _, err := anna.service.Holders(anna.ctx, managed, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range holders {
		if strings.Contains(h.Name, dash(anna.prefix)) || strings.Contains(h.Name, dash(ben.prefix)) || h.Name == tcpKey {
			t.Errorf("Paperboat's edge is told %s, which own edges hold", h.Name)
		}
	}

	// the port is listened on by the edges Anna has in the tunnel's region, and by no other
	for _, node := range []string{anna.node, anna.backupNode, third, shared, ben.node, managed} {
		listens := anna.text(t, `SELECT ($2=ANY(paperboat.node_entries_v1($1)))::text`, node, entry) == "true"
		inRegion := node != ben.node && node != managed && anna.text(t, `SELECT region FROM control_tunnel_nodes WHERE id=$1`, node) == region
		if listens != inRegion {
			t.Errorf("%s listens for the port: %v, want %v", node, listens, inRegion)
		}
	}

	// once the shared edge is no longer in Ben's pool, his edge hears of nobody and it of nothing of his
	ben.exec(t, `UPDATE selfhost_pool_policies SET installation_ids=ARRAY[$2]::text[] WHERE scope_id=$1`, ben.account, ben.node)
	if got := peers(ben.node); got != "" {
		t.Errorf("Ben's edge still hears of %s", got)
	}
	if got := peers(shared); strings.Contains(got, benMark) || strings.Contains(got, ben.node) {
		t.Errorf("the shared edge still hears of Ben: %s", got)
	}
}

// A workspace has three own regions, the nearest outside its pair and none with a relay. The machine is asked to measure one node there,
// which it may not prefer, and the sweep then brings the region in. No node of another workspace or of Paperboat is ever named.
func TestOwnRegionOutsideThePairIsMeasured(t *testing.T) {
	f, other := newRegionFixture(t), newAgentFixture(t, "ownother")
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	near := f.addNode(t, "near", "near_"+f.prefix)
	f.own(t, []string{f.ra, f.rb}, f.node, f.backupNode, near)
	other.own(t, []string{"other-region"}, other.node)
	f.addNode(t, "managed", f.ra) // Paperboat's, in a region of the same name
	measured := func() map[string]runtimewire.EdgeCandidate {
		t.Helper()
		_, out := f.attach(t)
		got := map[string]runtimewire.EdgeCandidate{}
		for _, c := range out.EdgeCandidates {
			got[c.NodeID] = c
		}
		return got
	}
	got := measured()
	if len(got) != 3 || got[f.node].MeasureOnly || got[f.backupNode].MeasureOnly || !got[near].MeasureOnly {
		t.Fatalf("candidates %+v, want the two held nodes and %s to measure only", got, near)
	}
	report := func(nearest int64) {
		f.request.EdgeLatency = nil
		for node, ms := range map[string]int64{f.node: 20, f.backupNode: 200, near: nearest} {
			f.request.EdgeLatency = append(f.request.EdgeLatency, runtimewire.EdgeLatency{NodeID: node, ProcessEpoch: got[node].ProcessEpoch, RTTMilliseconds: ms})
		}
		measured()
	}
	report(900) // the first times place the workspace at once (TestFirstReportPlacesTheWorkspace); later ones wait for the sweep
	f.exec(t, `UPDATE workspace_edge_sets SET assigned_at=now()-interval '1 minute' WHERE scope_id=$1`, f.account)
	f.request.EdgePreference = &runtimewire.EdgePreference{PrimaryNodeID: near, PrimaryProcessEpoch: got[near].ProcessEpoch}
	report(5)
	if n := f.text(t, `SELECT count(*)::text FROM machine_edge_placements WHERE machine_id=$1`, f.machine); n != "0" {
		t.Fatal("a node to measure only was taken as the preferred one")
	}
	if _, err := edgeset.Sweep(f.ctx, f.database, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	if regions := f.text(t, `SELECT array_to_string(regions,',') FROM workspace_edge_sets WHERE scope_id=$1`, f.account); regions != "near_"+f.prefix+","+f.ra {
		t.Fatalf("pair %s, want near_%s and %s (nearestFirst puts 5 ms before 20 ms)", regions, f.prefix, f.ra)
	}
	f.request.EdgePreference, f.request.EdgeLatency = nil, nil
	if got = measured(); !got[f.backupNode].MeasureOnly || got[near].MeasureOnly {
		t.Fatalf("candidates after the move %+v", got)
	}
}

// Browser terminals of a workspace with own edges use Paperboat's: one connection to each of two regions, two different nodes of the only
// region, or the only node.
func TestTerminalConnectionsOfAWorkspaceWithOwnEdges(t *testing.T) {
	for _, c := range []struct{ first, second, want, regions int }{{3, 2, 2, 2}, {3, 0, 2, 1}, {1, 0, 1, 1}} {
		t.Run(fmt.Sprintf("%d+%d", c.first, c.second), func(t *testing.T) {
			f := newRegionFixture(t)
			f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
			f.own(t, []string{f.ra, f.rb}, f.node, f.backupNode)
			// managed nodes of other tests are not this one's
			f.exec(t, `UPDATE control_tunnel_nodes SET ready=false WHERE id NOT LIKE $1`, f.prefix+"%")
			region := map[string]string{}
			for in, n := range map[string]int{"m1": c.first, "m2": c.second} {
				for i := range n {
					region[f.addNode(t, fmt.Sprint(in, i), in+"_"+f.prefix)] = in
				}
			}
			nodes, out := f.attach(t)
			terminals := out.TerminalEdgeNodeIDs
			regions := map[string]bool{}
			for _, n := range terminals {
				regions[region[n]] = true
			}
			if len(terminals) != c.want || len(slices.Compact(sorted(terminals))) != c.want || len(regions) != c.regions || regions[""] {
				t.Fatalf("terminal connections %v, want %d different nodes of %d regions", terminals, c.want, c.regions)
			}
			if len(nodes) != c.want+2 || !slices.Equal(nodes[:c.want], terminals) {
				t.Fatalf("connections %v, want the terminals' first and the two own edges", nodes)
			}
		})
	}
}
