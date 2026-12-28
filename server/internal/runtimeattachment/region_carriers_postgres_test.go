package runtimeattachment

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// regionFixture is the agent fixture with its workspace's pair stored as two regions: ra holds the fixture's first
// edge, rb its backup edge, and nodes added with addNode join either (or neither).
type regionFixture struct {
	*agentFixture
	ra, rb string
}

func newRegionFixture(t *testing.T) *regionFixture {
	f := &regionFixture{agentFixture: newAgentFixture(t, "regions")}
	f.ra, f.rb = "ra_"+f.prefix, "rb_"+f.prefix
	f.exec(t, `UPDATE control_tunnel_nodes SET region=CASE WHEN id=$1 THEN $3 ELSE $4 END WHERE id IN ($1,$2)`, f.node, f.backupNode, f.ra, f.rb)
	f.exec(t, `INSERT INTO workspace_edge_sets(scope_kind,scope_id,mode,regions) VALUES('account',$1,'managed-only',$2)`, f.account, []string{f.ra, f.rb})
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
		// Carrier rows reference their node without a cascade: delete them first or the nodes below leak into later tests.
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM runtime_carrier_attachments WHERE machine_id=$1`, f.machine)
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM control_tunnel_nodes WHERE id LIKE $1`, f.prefix+"_x%")
	})
	return f
}

// addNode adds a ready edge of region and returns its id.
func (f *regionFixture) addNode(t *testing.T, name, region string) string {
	id := f.prefix + "_x" + name
	f.exec(t, `INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,carrier_server_spki_sha256,carrier_server_certificate_chain_pem)
VALUES($1,'default','1.0','epoch_'||$2,'ready',true,now(),$3,$1,ARRAY['edge']::text[],ARRAY['http3','http2']::text[],0,now(),now()+interval '1 hour',$2||'.example.test',7272,7273,'sha256:'||repeat('3',64),'fixture certificate')`, id, name, region)
	return id
}

func (f *regionFixture) drain(t *testing.T, node, deadline string) {
	f.exec(t, `UPDATE control_tunnel_nodes SET state='draining',ready=false,drain_deadline=now()+$2::interval WHERE id=$1`, node, deadline)
}

// attach returns the nodes of every carrier of the answer, in answer order, and the answer.
func (f *regionFixture) attach(t *testing.T) ([]string, runtimewire.HostAdmission) {
	t.Helper()
	out, err := f.service.Attach(f.ctx, f.proof, f.request)
	if err != nil {
		t.Fatal(err)
	}
	nodes := []string{out.Binding.EdgeNodeID}
	if out.Backup != nil {
		nodes = append(nodes, out.Backup.Binding.EdgeNodeID)
	}
	for _, a := range out.More {
		nodes = append(nodes, a.Binding.EdgeNodeID)
	}
	return nodes, out
}

func (f *regionFixture) held(t *testing.T) []string {
	t.Helper()
	rows, err := f.database.SQL().QueryContext(f.ctx, `SELECT edge_node_id FROM runtime_carrier_attachments WHERE route_id=$1 ORDER BY edge_node_id`, f.route)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	return out
}

// A machine holds carriers to at most two nodes of each of its two regions, always different ones, the primary region's first.
func TestMachineNodesPerRegion(t *testing.T) {
	for _, c := range []struct{ primary, backup, other, want, wantPrimary int }{
		{1, 0, 0, 1, 1}, {2, 0, 0, 2, 2}, {5, 0, 0, 2, 2}, {2, 1, 0, 3, 2}, {5, 5, 0, 4, 2}, {5, 5, 5, 4, 2},
	} {
		t.Run(fmt.Sprintf("%d+%d+%d", c.primary, c.backup, c.other), func(t *testing.T) {
			f := newRegionFixture(t)
			region := map[string]string{f.node: f.ra, f.backupNode: f.rb}
			add := func(name, in string, have, n int) {
				for i := have; i < n; i++ {
					region[f.addNode(t, name+string(rune('a'+i)), in)] = in
				}
			}
			add("p", f.ra, 1, c.primary)
			add("b", f.rb, 1, c.backup)
			add("o", "rc_"+f.prefix, 0, c.other)
			if c.backup == 0 {
				f.drain(t, f.backupNode, "10 minutes")
			}
			nodes, _ := f.attach(t)
			perRegion := map[string]int{}
			for _, n := range nodes {
				perRegion[region[n]]++
			}
			if len(nodes) != c.want || len(slices.Compact(sorted(nodes))) != c.want || perRegion[f.ra] != c.wantPrimary || perRegion["rc_"+f.prefix] != 0 || region[nodes[0]] != f.ra {
				t.Fatalf("carriers=%v per region %v, want %d different nodes, %d of the primary region, which comes first", nodes, perRegion, c.want, c.wantPrimary)
			}
			if len(nodes) > runtimewire.MaximumRegionCarriers {
				t.Fatalf("%d carriers", len(nodes))
			}
		})
	}
	if runtimewire.MaximumRegionCarriers != 4 {
		t.Fatal("machine_edge_nodes_v1 chooses 2 nodes of each of 2 regions; keep it and MaximumRegionCarriers in step")
	}
}

// The machines of a workspace spread over all nodes of a region. A new node takes over only its share of them, and the machines of a
// node that dies each go to another node while keeping the one they have.
func TestMachinesSpreadOverTheNodesOfARegion(t *testing.T) {
	f := newRegionFixture(t)
	f.drain(t, f.backupNode, "10 minutes")
	for _, name := range []string{"a", "b", "c", "d"} {
		f.addNode(t, name, f.ra)
	}
	const machines = 300
	choice := func() map[string][]string {
		t.Helper()
		out := map[string][]string{}
		rows, err := f.database.SQL().QueryContext(f.ctx, `SELECT m::text,c.node_id FROM generate_series(1,$2) m CROSS JOIN LATERAL paperboat.machine_edge_nodes_v1('machine_'||m,$1,NULL) c ORDER BY 1,2`, f.account, machines)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var machine, node string
			if err := rows.Scan(&machine, &node); err != nil {
				t.Fatal(err)
			}
			out[machine] = append(out[machine], node)
		}
		return out
	}
	load := func(all map[string][]string) map[string]int {
		n := map[string]int{}
		for machine, nodes := range all {
			if len(nodes) != 2 {
				t.Fatalf("machine %s is on %v", machine, nodes)
			}
			n[nodes[0]]++
			n[nodes[1]]++
		}
		return n
	}
	five := choice()
	for node, n := range load(five) {
		if n < 80 || n > 160 { // 120 each if even
			t.Errorf("%s has %d of %d machines on 5 nodes", node, n, machines)
		}
	}
	added := f.addNode(t, "e", f.ra)
	six := choice()
	moved := 0
	for machine, nodes := range six {
		for _, n := range nodes {
			if !slices.Contains(five[machine], n) {
				if moved++; n != added {
					t.Errorf("machine %s moved to %s, which is not the new node", machine, n)
				}
			}
		}
	}
	if moved == 0 || moved > 150 { // 100 if even
		t.Errorf("%d of %d machines moved to the new node", moved, machines)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET last_heartbeat_at=now()-interval '16 seconds' WHERE id=$1`, added)
	for machine, nodes := range choice() {
		if !slices.Equal(nodes, five[machine]) {
			t.Fatalf("after the node died machine %s is on %v, want %v", machine, nodes, five[machine])
		}
	}
}

// A node a machine holds a carrier to dies: the next attach has another node of the region in its place, and the other carrier stays.
func TestAttachReplacesADeadNode(t *testing.T) {
	f := newRegionFixture(t)
	f.addNode(t, "a2", f.ra)
	f.addNode(t, "a3", f.ra)
	before, _ := f.attach(t)
	dead := before[0]
	f.exec(t, `UPDATE control_tunnel_nodes SET last_heartbeat_at=now()-interval '16 seconds' WHERE id=$1`, dead)
	after, _ := f.attach(t)
	if len(after) != 3 || slices.Contains(after, dead) || !slices.Contains(after, before[1]) || !slices.Contains(after, f.backupNode) {
		t.Fatalf("carriers %v, then without %s %v", before, dead, after)
	}
}

func TestAttachSkipsDrainingNodeAndKeepsSameRegionNode(t *testing.T) {
	f := newRegionFixture(t)
	second := f.addNode(t, "a2", f.ra)
	f.drain(t, second, "10 minutes")
	nodes, _ := f.attach(t)
	if !slices.Equal(sorted(nodes), sorted([]string{f.node, f.backupNode})) {
		t.Fatalf("carriers=%v, want %s and %s without the draining %s", nodes, f.node, f.backupNode, second)
	}
}

// The primary region is all draining: the machine is served from the backup region, and its terminal carrier is there.
func TestAttachFallsBackToBackupRegion(t *testing.T) {
	f := newRegionFixture(t)
	second := f.addNode(t, "a2", f.ra)
	f.drain(t, f.node, "10 minutes")
	f.drain(t, second, "10 minutes")
	nodes, out := f.attach(t)
	if !slices.Equal(nodes, []string{f.backupNode}) || out.ActiveEdgeNodeID != f.backupNode {
		t.Fatalf("carriers=%v active=%q, want only %s", nodes, out.ActiveEdgeNodeID, f.backupNode)
	}
}

// Drain lets existing connections finish: the carrier on a draining node stays valid, and its row stays through a
// re-attach, until the node's drain deadline; Drain and move's short deadline ends it quickly.
func TestCarrierStaysValidOnDrainingNodeUntilItsDeadline(t *testing.T) {
	f := newRegionFixture(t)
	second := f.addNode(t, "a2", f.ra)
	f.attach(t)
	valid := func() bool {
		t.Helper()
		var ok bool
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,'epoch_a2',false)`, f.route, second).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !valid() {
		t.Fatal("a carrier on a ready node is not valid")
	}
	f.drain(t, second, "10 minutes")
	if !valid() {
		t.Fatal("a carrier on a node in Drain is invalid before its deadline")
	}
	nodes, out := f.attach(t)
	if slices.Contains(nodes, second) || !slices.Contains(f.held(t), second) {
		t.Fatalf("answer %v and held %v: the draining node must leave the answer but keep its row until the deadline", nodes, f.held(t))
	}
	if out.ActiveEdgeNodeID == second || out.ActiveEdgeNodeID == "" {
		t.Fatalf("the terminal carrier stayed on the draining node: %q", out.ActiveEdgeNodeID)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET drain_deadline=now()-interval '1 second' WHERE id=$1`, second)
	if valid() {
		t.Fatal("a carrier on a node past its drain deadline is still valid")
	}
	f.attach(t)
	if slices.Contains(f.held(t), second) {
		t.Fatalf("the row of a node past its deadline survived a re-attach: %v", f.held(t))
	}
	// A draining node without a deadline (not the state Drain writes) gives no grace.
	f.exec(t, `UPDATE control_tunnel_nodes SET state='draining',ready=false,drain_deadline=NULL WHERE id=$1`, f.node)
	var ok bool
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT paperboat.runtime_carrier_valid($1,$2,'epoch_endpoint',false)`, f.route, f.node).Scan(&ok); err != nil || ok {
		t.Fatalf("a draining node without a deadline kept its carrier valid: %v %v", ok, err)
	}
}

func sorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}

// selfHosted turns the workspace into a self-hosted-only one whose own server is the fixture's backup node (region rb),
// and adds managed nodes: the fixture's first edge (region ra) and one in a second managed region, plus a second node
// of ra that must not be taken for terminals (one carrier per managed region).
func (f *regionFixture) selfHosted(t *testing.T) (secondManaged, extraInFirst string) {
	t.Helper()
	f.exec(t, `UPDATE control_tunnel_nodes SET tls_spki_sha256=decode(repeat('ab',32),'hex') WHERE id=$1`, f.backupNode)
	f.exec(t, `INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,decode(repeat('01',32),'hex'),decode(repeat('02',32),'hex'),'fixture','own server','tunnel','account',$3,$1,true)`, f.prefix+"_own", f.backupNode, f.account)
	f.exec(t, `INSERT INTO selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2]::text[])`, f.account, f.prefix+"_own")
	f.exec(t, `UPDATE workspace_edge_sets SET mode='self-hosted-only',regions=ARRAY[$2]::text[] WHERE scope_kind='account' AND scope_id=$1`, f.account, f.rb)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM selfhost_pool_policies WHERE scope_id=$1`, f.account)
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM selfhost_installations WHERE id=$1`, f.prefix+"_own")
	})
	return f.addNode(t, "m2", "rm_"+f.prefix), f.addNode(t, "a2", f.ra)
}

func (f *regionFixture) regionOf(t *testing.T, node string) string {
	t.Helper()
	var region string
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT region FROM control_tunnel_nodes WHERE id=$1`, node).Scan(&region); err != nil {
		t.Fatal(err)
	}
	return region
}

// A self-hosted-only workspace's terminals do not depend on one managed edge: its machine holds a terminal carrier on a
// managed node of each of two managed regions (not two of one), in front of its own server.
func TestAttachSelfHostedHoldsTwoManagedTerminalCarriersInTwoRegions(t *testing.T) {
	f := newRegionFixture(t)
	f.selfHosted(t)
	nodes, out := f.attach(t)
	if len(nodes) != 3 || nodes[2] != f.backupNode || len(out.TerminalEdgeNodeIDs) != 2 || !slices.Equal(out.TerminalEdgeNodeIDs, nodes[:2]) {
		t.Fatalf("carriers=%v terminals=%v, want two managed terminal carriers then the own server %s", nodes, out.TerminalEdgeNodeIDs, f.backupNode)
	}
	if f.regionOf(t, nodes[0]) == f.regionOf(t, nodes[1]) {
		t.Fatalf("both terminal carriers are in region %s", f.regionOf(t, nodes[0]))
	}
	if out.ActiveEdgeNodeID != out.TerminalEdgeNodeIDs[0] {
		t.Fatalf("active=%q, want the first terminal carrier %q", out.ActiveEdgeNodeID, out.TerminalEdgeNodeIDs[0])
	}
	if held := f.held(t); len(held) != 3 {
		t.Fatalf("held rows=%v", held)
	}
}

// Managed region 1 down: the active terminal carrier moves to the other managed region.
func TestManagedTerminalFailsOverToSecondRegion(t *testing.T) {
	f := newRegionFixture(t)
	f.selfHosted(t)
	_, first := f.attach(t)
	active, other := first.TerminalEdgeNodeIDs[0], first.TerminalEdgeNodeIDs[1]
	if first.ActiveEdgeNodeID != active {
		t.Fatalf("active=%q, want %q", first.ActiveEdgeNodeID, active)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET ready=false WHERE region=$1 AND id LIKE $2`, f.regionOf(t, active), f.prefix+"%")
	nodes, second := f.attach(t)
	// With one region left, a second node of it may be the failover.
	if second.ActiveEdgeNodeID != other || second.TerminalEdgeNodeIDs[0] != other || slices.Contains(nodes, active) {
		t.Fatalf("after region %s went down: carriers=%v active=%q terminals=%v, want the terminal carrier on %s", f.regionOf(t, active), nodes, second.ActiveEdgeNodeID, second.TerminalEdgeNodeIDs, other)
	}
}

// A workspace's own edge that changed its IP address keeps its carrier host, which its certificate names: a machine that attaches
// afterwards is told where to dial it, on the same carrier session. Paperboat's edges are dialed by name.
func TestAttachSaysWhereAnOwnEdgeAnswers(t *testing.T) {
	f := newRegionFixture(t)
	f.selfHosted(t)
	f.exec(t, `UPDATE control_tunnel_nodes SET carrier_endpoint_host='192.0.2.10' WHERE id=$1`, f.backupNode)
	session := ""
	for _, address := range []string{"", "192.0.2.10", "192.0.2.20"} {
		f.exec(t, `UPDATE control_tunnel_nodes SET public_ingress_ipv4=NULLIF($2,'')::inet,public_ingress_verified_at=CASE WHEN $2<>'' THEN now() END WHERE id=$1`, f.backupNode, address)
		_, out := f.attach(t)
		own := out.More[len(out.More)-1]
		if own.Binding.EdgeNodeID != f.backupNode || own.EdgeAddress != address || !strings.Contains(own.EdgeEndpoints[0], "192.0.2.10") || out.EdgeAddress != "" {
			t.Fatalf("verified at %q: the own edge is %s at %q dialed at %q, a managed one at %q", address, own.Binding.EdgeNodeID, own.EdgeEndpoints, own.EdgeAddress, out.EdgeAddress)
		}
		if session != "" && own.Binding.SessionID != session {
			t.Fatalf("verified at %q: the carrier session changed", address)
		}
		session = own.Binding.SessionID
	}
}

// The pair of a new workspace is a guess until a machine of it has measured the regions. Its first report places the workspace, and the
// same answer already names the carriers there; a later report leaves the pair to the sweep.
func TestFirstReportPlacesTheWorkspace(t *testing.T) {
	f := newRegionFixture(t)
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	regions := map[string]string{f.node: f.ra, f.backupNode: f.rb}
	for _, name := range []string{"third", "fourth"} {
		regions[f.addNode(t, name, "r"+name+"_"+f.prefix)] = "r" + name + "_" + f.prefix
	}
	for node := range regions {
		f.exec(t, `UPDATE control_tunnel_nodes SET public_ingress_ipv4='192.0.2.1',public_ingress_verified_at=now() WHERE id=$1`, node)
	}
	pair := func() (regions []string) {
		t.Helper()
		if err := f.database.Pool().QueryRow(f.ctx, `SELECT regions FROM workspace_edge_sets WHERE scope_id=$1`, f.account).Scan(&regions); err != nil {
			t.Fatal(err)
		}
		return regions
	}
	_, out := f.attach(t)
	guessed := pair()
	report := func(near ...string) {
		f.request.EdgeLatency = nil
		for _, c := range out.EdgeCandidates {
			rtt := int64(300)
			if i := slices.Index(near, c.Region); i >= 0 {
				rtt = int64(5 + 20*i)
			}
			f.request.EdgeLatency = append(f.request.EdgeLatency, runtimewire.EdgeLatency{NodeID: c.NodeID, ProcessEpoch: c.ProcessEpoch, RTTMilliseconds: rtt})
		}
	}
	var near []string
	for _, c := range out.EdgeCandidates {
		if regions[c.NodeID] != "" && !slices.Contains(guessed, c.Region) && len(near) < 2 {
			near = append(near, c.Region)
		}
	}
	if len(near) != 2 {
		t.Fatalf("a new machine has to measure every region: %+v, pair %v", out.EdgeCandidates, guessed)
	}
	report(near...)
	nodes, _ := f.attach(t)
	if got := pair(); !slices.Equal(got, near) {
		t.Fatalf("pair %v after the first report, want %v", got, near)
	}
	if len(nodes) != 2 || regions[nodes[0]] != near[0] || regions[nodes[1]] != near[1] {
		t.Fatalf("carriers %v, want one in each of %v", nodes, near)
	}
	report(near[1], guessed[0])
	f.attach(t)
	if got := pair(); !slices.Equal(got, near) {
		t.Fatalf("a later report moved the pair at once: %v", got)
	}
}

// With 12 regions of 8 nodes a machine measures one of each, and the nodes it holds push no region out. One whose machine is a relay too is
// measured at the relay.
func TestEveryRegionIsMeasured(t *testing.T) {
	f := newRegionFixture(t)
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	nodes := []string{f.node, f.backupNode}
	for region := range 12 {
		for node := range 8 {
			nodes = append(nodes, f.addNode(t, fmt.Sprintf("m%02d-%d", region, node), fmt.Sprintf("m%02d_%s", region, f.prefix)))
		}
	}
	f.own(t, []string{f.ra, f.rb}, nodes...)
	relay := f.addNode(t, "relay", f.ra)
	f.exec(t, `UPDATE control_tunnel_nodes SET roles=ARRAY['relay']::text[],transports=ARRAY['derp_quic']::text[],endpoint_host='relay.example.test',endpoint_tcp_port=8443,tls_spki_sha256=sha256(convert_to(id,'UTF8')) WHERE id=$1`, relay)
	f.exec(t, `INSERT INTO selfhost_installations(id,node_id,server_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
 VALUES($1,$1,$2,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','own fixture','relay','account',$3,$1,true)`, relay, f.node, f.account)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM selfhost_installations WHERE id=$1`, relay)
	})
	_, out := f.attach(t)
	perRegion := map[string]int{}
	for _, c := range out.EdgeCandidates {
		perRegion[c.Region]++
		if c.NodeID == f.node && (c.RelayNodeID != relay || c.ProbeAddress != "relay.example.test:8443") || c.NodeID != f.node && c.RelayNodeID != "" {
			t.Fatalf("candidate %+v, relay %s on %s", c, relay, f.node)
		}
	}
	if len(perRegion) != 14 || len(out.EdgeCandidates) != 14 {
		t.Fatalf("%d candidates, per region %v", len(out.EdgeCandidates), perRegion)
	}
}
