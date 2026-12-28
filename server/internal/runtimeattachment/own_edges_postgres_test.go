package runtimeattachment

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// own puts nodes in the account's pool of own edges, regions the pair. A node that is another account's already is shared with this one.
func (f *agentFixture) own(t *testing.T, regions []string, nodes ...string) {
	t.Helper()
	for _, n := range nodes {
		f.exec(t, `UPDATE paperboat.control_tunnel_nodes SET tls_spki_sha256=sha256(convert_to(id,'UTF8')),public_ingress_ipv4='192.0.2.10',public_ingress_verified_at=now(),carrier_server_spki_sha256='sha256:'||encode(sha256(convert_to(id,'UTF8')),'hex') WHERE id=$1`, n)
		f.exec(t, `INSERT INTO paperboat.selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) SELECT $1,'account',$2,'n','n',region,'192.0.2.10' FROM paperboat.control_tunnel_nodes WHERE id=$1 ON CONFLICT DO NOTHING`, n, f.account)
		f.exec(t, `INSERT INTO paperboat.selfhost_server_accounts(server_id,scope_kind,scope_id,region,slug) SELECT server_id,'account',$2,region,'n' FROM paperboat.selfhost_servers WHERE server_id=$1 AND scope_id<>$2`, n, f.account)
		f.exec(t, `INSERT INTO paperboat.selfhost_installations(id,node_id,server_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','own fixture','tunnel','account',$2,$1,true) ON CONFLICT DO NOTHING`, n, f.account)
	}
	f.exec(t, `INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',$2)`, f.account, nodes)
	f.exec(t, `INSERT INTO paperboat.workspace_edge_sets(scope_kind,scope_id,mode,regions) VALUES('account',$1,'self-hosted-only',$2)`, f.account, regions)
	t.Cleanup(func() {
		for _, query := range []string{`DELETE FROM paperboat.endpoints WHERE account_id=$1`, `DELETE FROM paperboat.tunnel_routes WHERE tunnel_id IN (SELECT id FROM paperboat.tunnels WHERE account_id=$1)`,
			`DELETE FROM paperboat.tunnels WHERE account_id=$1`, `DELETE FROM paperboat.tunnel_public_ports WHERE owner='account:'||$1`, `DELETE FROM paperboat.runtime_carrier_attachments WHERE account_id=$1`,
			`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, `DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`} {
			if _, err := f.database.SQL().ExecContext(f.ctx, query, f.account); err != nil {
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

// Three tunnels of one machine, each pinned to another node of a region of five: the machine holds two of them, chosen as without pins, and
// every tunnel may be served there; each pinned node is told who holds its tunnel, so it passes the visitors on.
func TestPinnedTunnelsWorkOnNodesTheMachineIsNotOn(t *testing.T) {
	f := newRegionFixture(t)
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	nodes := []string{f.node}
	for _, name := range []string{"a", "b", "c", "d"} {
		nodes = append(nodes, f.addNode(t, name, f.ra))
	}
	f.own(t, []string{f.ra}, nodes...)
	f.exec(t, `UPDATE control_tunnel_nodes SET ready=false WHERE id=$1`, f.backupNode)
	f.request.Capabilities = []string{runtimewire.CapabilityEndpoints, runtimewire.CapabilityTunnelEndpoints}
	on, _ := f.attach(t)
	if len(on) != 2 {
		t.Fatalf("carriers %v, want 2", on)
	}
	var pinned []string // three nodes the machine is not on
	for _, n := range nodes {
		if !slices.Contains(on, n) {
			pinned = append(pinned, n)
		}
	}
	keys := map[string]string{}
	for i, node := range pinned {
		id := fmt.Sprintf("%s_pin%d", f.prefix, i)
		f.exec(t, `INSERT INTO tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'public','endpoint_'||overlay(overlay(gen_random_uuid()::text PLACING '4' FROM 15) PLACING '8' FROM 20),'https://'||replace($1,'_','-')||'.tunnel.example.test',$3,$2)`, id, f.account, f.machine)
		f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,origin_scheme,origin_address,preserve_host,created_by_actor_id,updated_by_actor_id,public_tcp_listener_id,public_tcp_port)
 VALUES('rte_'||$1,$1,'default','tcp','managed',replace($1,'_','-')||'.tunnel.example.test','tcp','127.0.0.1:1',false,$2,$2,'listener_'||$1,$3)`, id, f.account, 24741+i)
		f.exec(t, `INSERT INTO endpoints(id,kind,account_id,agent_machine_id,access_mode,lifetime,tunnel_id) VALUES($1,'tunnel',$2,$3,'public','persistent',$1)`, id, f.account, f.machine)
		f.exec(t, `INSERT INTO endpoint_routes(id,endpoint_id,hostname,protocol,tunnel_route_id) VALUES($1,$1,replace($1,'_','-')||'.tunnel.example.test','tcp','rte_'||$1)`, id)
		f.exec(t, `INSERT INTO selfhost_placements(resource_kind,resource_id,installation_id) VALUES('tunnel',$1,$2)`, id, node)
		t.Cleanup(func() { f.exec(t, `DELETE FROM selfhost_placements WHERE resource_id=$1`, id) })
		for _, holder := range on {
			if f.text(t, `SELECT paperboat.node_route_eligible($1,$2,'rte_'||$3)::text`, holder, f.account, id) != "true" {
				t.Errorf("%s may not serve the tunnel pinned to %s", holder, node)
			}
		}
		keys[node] = nodemesh.TCPKey(nodemesh.EntryPort{Entry: f.text(t, `SELECT paperboat.edge_entry_v1($1,$2,NULL,entry_region) FROM tunnels WHERE id=$3`, node, f.account, id), Port: uint16(24741 + i)})
	}
	again, _ := f.attach(t)
	if !slices.Equal(sorted(again), sorted(on)) {
		t.Fatalf("the pins changed the machine's nodes from %v to %v", on, again)
	}
	f.exec(t, `UPDATE endpoint_edge_assignments SET observed_ready=true,observed_at=now() WHERE endpoint_id LIKE $1`, f.prefix+"_pin%")
	for node, key := range keys {
		holders, _, err := f.service.Holders(f.ctx, node, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(holders, func(h nodemesh.Holder) bool { return h.Name == key })
		if i < 0 || !slices.Equal(holders[i].NodeIDs, sorted(on)) {
			t.Errorf("%s is told %v, want %s held by %v", node, holders, key, sorted(on))
		}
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
