package selfhost

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/nodedrain"
)

// operator is an admin of this server's panel.
func (f *enrollFixture) operator() string {
	id := "opr_" + strings.ReplaceAll(randomIdentity(), "-", "")
	f.exec(`INSERT INTO paperboat.operator_accounts(id,email,password_hash,role) VALUES($1,$1||'@example.test','x','admin')`, id)
	f.t.Cleanup(func() { f.exec(`DELETE FROM paperboat.operator_accounts WHERE id=$1`, id) })
	return id
}

// globalRegion is a region of this server, for everyone.
func (f *enrollFixture) globalRegion() string {
	id := "g" + strings.ReplaceAll(randomIdentity(), "-", "")[:12]
	f.exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,$1)`, id)
	f.t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_join_tokens WHERE region=$1`, id)
		f.exec(`DELETE FROM paperboat.selfhost_servers WHERE region=$1`, id)
		f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, id)
	})
	return id
}

// globalNode finds the node called id among the nodes for everyone.
func (f *enrollFixture) globalNode(operator, id string) (Server, bool) {
	f.t.Helper()
	list, err := f.service.ListServers(f.t.Context(), operator, Scope{}, true)
	if err != nil {
		f.t.Fatal(err)
	}
	n := slices.IndexFunc(list, func(v Server) bool { return v.ID == id })
	if n < 0 {
		return Server{}, false
	}
	return list[n], true
}

// A node for everyone is added with the same kind of line as an owner's server, by an admin only, and has the same switches.
func TestAnInstallLineAddsANodeForEveryone(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	f.service.Global = GlobalNode{TunnelDomain: "tunnel.example.test", RuntimeDomain: "runtime.example.test"}
	name := region + "-1"
	if _, _, err := f.service.CreateJoin(t.Context(), operator, Scope{}, "no-such-region", "1", "Rack 1", true); !errors.Is(err, ErrRegionNotFound) {
		t.Fatalf("a line for a region that is not there: %v", err)
	}
	if _, _, err := f.service.CreateJoin(t.Context(), f.owner, Scope{Kind: "global"}, region, "1", "Rack 1", false); err == nil {
		t.Fatal("a customer made the line of a node for everyone")
	}
	join, token, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, "1", "Rack 1", true)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.service.JoinTarget(t.Context(), token)
	if err != nil || target.Region != region || target.Name != "Rack 1" || target.Node == nil || *target.Node != f.service.Global {
		t.Fatalf("where the node goes: %+v %v", target, err)
	}
	if err = f.join(newServer(t, region), token); err != nil {
		t.Fatal(err)
	}
	v, found := f.globalNode(operator, name)
	if !found || v.Name != "Rack 1" || v.Region != region || !v.Paired || !v.Tunnels.On || !v.Relay.On || len(v.NodeIDs) != 2 {
		t.Fatalf("node: %+v", v)
	}
	if now, err := f.service.GetJoin(t.Context(), operator, join.JoinID, true); err != nil || now.ServerID != v.ServerID {
		t.Fatalf("after the join: %+v %v", now, err)
	}

	// Nobody else sees or changes it, and an operator reaches no customer's server here.
	off, on := false, true
	if _, err = f.service.GetServer(t.Context(), f.owner, Scope{}, v.ServerID, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("a customer read it: %v", err)
	}
	if _, err = f.service.ChangeServer(t.Context(), f.owner, Scope{}, v.ServerID, ServerChange{Relay: &off}, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("a customer changed it: %v", err)
	}
	if err = f.service.RemoveServer(t.Context(), f.owner, Scope{}, v.ServerID, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("a customer removed it: %v", err)
	}
	if _, err = f.service.GetJoin(t.Context(), f.owner, join.JoinID, false); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("a customer read its line: %v", err)
	}
	f.region("Europe", "eu")
	mine, own := f.token("eu-1")
	if _, err = f.service.GetJoin(t.Context(), operator, mine.JoinID, true); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("an operator read a customer's line: %v", err)
	}
	if err = f.join(newServer(t, "eu"), own); err != nil {
		t.Fatal(err)
	}
	if _, err = f.service.GetServer(t.Context(), operator, Scope{}, f.servers()[0].ServerID, true); !errors.Is(err, ErrServerNotFound) {
		t.Fatalf("the nodes for everyone include a customer's: %v", err)
	}

	// The switches: relay off drains it, on takes it back, and the panel's older buttons no longer apply.
	revision := func() (n int64) {
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT sum(operator_revision) FROM paperboat.control_tunnel_nodes WHERE id=ANY($1)`, v.NodeIDs).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := revision()
	if v, err = f.service.ChangeServer(t.Context(), operator, Scope{}, v.ServerID, ServerChange{Relay: &off}, true); err != nil || v.Relay.On || v.Relay.Until == nil || !v.Tunnels.On || revision() != before+1 {
		t.Fatalf("relay off: %+v %v", v, err)
	}
	if v, err = f.service.ChangeServer(t.Context(), operator, Scope{}, v.ServerID, ServerChange{Relay: &on}, true); err != nil || !v.Relay.On || v.Relay.Until != nil {
		t.Fatalf("relay on: %+v %v", v, err)
	}
	// The last node that serves tunnels in the region stays, switched on and added.
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET state='ready',ready=true,last_heartbeat_at=now(),registry_expires_at=now()+interval '1 hour',public_ingress_ipv4='93.184.216.35',public_ingress_verified_at=now() WHERE id=ANY($1)`, v.NodeIDs)
	if _, err = f.service.ChangeServer(t.Context(), operator, Scope{}, v.ServerID, ServerChange{Tunnels: &off}, true); !errors.Is(err, nodedrain.ErrLastServingEdge) {
		t.Fatalf("the last edge was switched off: %v", err)
	}
	if err = f.service.RemoveServer(t.Context(), operator, Scope{}, v.ServerID, true); !errors.Is(err, nodedrain.ErrLastServingEdge) {
		t.Fatalf("the last edge was removed: %v", err)
	}
	f.exec(`UPDATE paperboat.operator_regions SET enabled=false WHERE id=$1`, region)
	if err = f.service.RemoveServer(t.Context(), operator, Scope{}, v.ServerID, true); err != nil {
		t.Fatal(err)
	}
	if _, found = f.globalNode(operator, name); found {
		t.Fatal("a removed node is still listed")
	}
	var events []string
	for _, event := range []string{"server.line_created", "server.changed", "server.enrolled", "server.removed"} {
		var n int
		if err = f.store.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.audit_events WHERE actor_user_id=$1 AND event_type=$2`, operator, event).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			events = append(events, event)
		}
	}
	if len(events) != 4 {
		t.Fatalf("recorded only %v", events)
	}
}

func TestTheLineOfANodeForEveryoneIsRefusedWithWhatToDo(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	node := newServer(t, region)
	_, token, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, "1", "Rack 1", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{`status='disabled'`, `role='operations'`} {
		f.exec(`UPDATE paperboat.operator_accounts SET `+change+` WHERE id=$1`, operator)
		wantJoinError(t, f.join(node, token), "join_not_allowed")
		f.exec(`UPDATE paperboat.operator_accounts SET status='active',role='admin' WHERE id=$1`, operator)
	}
	// The admin loses the right while the node is being asked.
	f.service.DialAddress = func(context.Context, string) (string, error) {
		f.exec(`UPDATE paperboat.operator_accounts SET role='operations' WHERE id=$1`, operator)
		return node.server.Listener.Addr().String(), nil
	}
	f.t.Cleanup(func() { f.forget(node) })
	wantJoinError(t, f.service.JoinServer(t.Context(), token, joinAddress, node.code()), "join_not_allowed")
	if _, found := f.globalNode(operator, region+"-1"); found {
		t.Fatal("a former admin's line added a node")
	}
	f.exec(`UPDATE paperboat.operator_accounts SET role='admin' WHERE id=$1`, operator)
	f.exec(`UPDATE paperboat.operator_regions SET enabled=false WHERE id=$1`, region)
	if err = f.join(node, token); err == nil || !strings.Contains(err.Error(), "turned off") {
		t.Fatalf("a region that is off: %v", err)
	}
	f.exec(`UPDATE paperboat.operator_regions SET enabled=true WHERE id=$1`, region)
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()-interval '1 second' WHERE region=$1`, region)
	err = f.join(node, token)
	wantJoinError(t, err, "join_expired")
	if !strings.Contains(err.Error(), "admin panel") || strings.Contains(err.Error(), "Open Network") {
		t.Fatalf("it names the wrong page: %v", err)
	}
	f.exec(`UPDATE paperboat.selfhost_join_tokens SET expires_at=now()+interval '1 hour' WHERE region=$1`, region)
	f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, region)
	wantJoinError(t, f.join(node, token), "join_region_removed")
}

// A node for everyone gets its name from its ID, and stays out while a port is closed: the panel shows which one.
func TestANodeForEveryoneWaitsForItsPorts(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}
	f.service.Names = &NodeNames{DB: f.service.database, Domain: "nodes.example.test", Publisher: names}
	closed := true
	f.service.PortProbeDial = func(_ context.Context, network, address string) (net.Conn, error) {
		if closed && network == "udp" && strings.HasSuffix(address, ":443") {
			return nil, context.DeadlineExceeded
		}
		return nil, syscall.ECONNREFUSED
	}
	join, token, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, "1", "Rack 1", true)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.service.JoinTarget(t.Context(), token)
	if err != nil || target.Node.EndpointHost != region+"-1.nodes.example.test" {
		t.Fatalf("its name: %+v %v", target.Node, err)
	}
	node := newServer(t, region)
	node.host = f.service.Names.NodeName(region + "-mine")
	wantJoinError(t, f.join(node, token), "join_refused") // a name of its own choice
	node.host = target.Node.EndpointHost
	wantJoinError(t, f.join(node, token), "join_unreachable")
	now, err := f.service.GetJoin(t.Context(), operator, join.JoinID, true)
	if err != nil || !strings.Contains(now.Failure, "UDP 443") || now.Ports == nil || node.claims.Load() != 0 {
		t.Fatalf("while UDP 443 is closed: %+v %v", now, err)
	}
	states := map[string]string{}
	for _, port := range now.Ports.Rules {
		states[port.Protocol+"/"+port.Ports] = port.State
		if wanted := port.Ports == "80" || strings.Contains(port.Ports, "-"); port.Optional != wanted {
			t.Fatalf("%s %s: optional %t", port.Protocol, port.Ports, port.Optional)
		}
	}
	if states["udp/443"] != portClosed || states["tcp/443"] != portOpen {
		t.Fatalf("ports: %v", states)
	}
	closed = false
	if err = f.join(node, token); err != nil {
		t.Fatal(err)
	}
	if now, err = f.service.GetJoin(t.Context(), operator, join.JoinID, true); err != nil || now.ServerID == "" || now.Ports != nil || now.Failure != "" {
		t.Fatalf("once it is open: %+v %v", now, err)
	}
	if !slices.Equal(names.published[node.host], []string{"93.184.216.35"}) {
		t.Fatalf("its record: %v", names.published)
	}
}

// The ID of a node for everyone is its public name: it is refused when it is one of Paperboat's own or another node has or will have it, and
// works again once that node is removed.
func TestTheIDOfANodeForEveryoneIsItsName(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}
	f.service.Names = &NodeNames{DB: f.service.database, Domain: "nodes.example.test", Publisher: names, Reserved: []string{region + "-own"}}
	f.service.PortProbeDial = func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }
	line := func(id string) (string, error) {
		_, token, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, strings.TrimPrefix(id, region+"-"), "Rack", true)
		return token, err
	}
	for _, node := range []string{"own", region + "-" + region + "-1", "-1", "Mumbai"} {
		if _, err := line(node); !errors.Is(err, ErrInvalid) {
			t.Fatalf("the node ID %s: %v", node, err)
		}
	}
	f.exec(`UPDATE paperboat.operator_regions SET display_name='Machine' WHERE id=$1`, region) // machine-1 is a computer's name
	if _, err := line("1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("the address of a computer: %v", err)
	}
	f.exec(`UPDATE paperboat.operator_regions SET display_name=id WHERE id=$1`, region)
	// Two at the same moment: one is refused.
	id := region + "-1"
	var tokens [2]string
	var errs [2]error
	var both sync.WaitGroup
	for i := range 2 {
		both.Go(func() { tokens[i], errs[i] = line(id) })
	}
	both.Wait()
	if (errs[0] == nil) == (errs[1] == nil) || !errors.Is(errors.Join(errs[:]...), ErrServerExists) {
		t.Fatalf("two install lines for one ID: %v", errs)
	}
	f.exec(`UPDATE paperboat.operator_regions SET display_name='Renamed' WHERE id=$1`, region) // the node keeps the address of its line
	add := func(token string) {
		t.Helper()
		node := newServer(t, region)
		node.host = id + ".nodes.example.test"
		f.t.Cleanup(func() { f.forget(node) })
		if err := f.join(node, token); err != nil {
			t.Fatal(err)
		}
	}
	add(tokens[0] + tokens[1])
	f.exec(`UPDATE paperboat.operator_regions SET display_name=id WHERE id=$1`, region)
	if _, err := line(id); !errors.Is(err, ErrServerExists) {
		t.Fatalf("the ID of a node: %v", err)
	}
	// With another ID the node keeps its name, so no other gets it.
	v, _ := f.globalNode(operator, id)
	renamed := region + "-2"
	if _, err := f.service.ChangeServer(t.Context(), operator, Scope{}, v.ServerID, ServerChange{ID: &renamed}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := line(id); !errors.Is(err, ErrServerExists) || !strings.Contains(err.Error(), "nodes.example.test") {
		t.Fatalf("the name of a node with another ID now: %v", err)
	}
	if err := f.service.RemoveServer(t.Context(), operator, Scope{}, v.ServerID, true); err != nil {
		t.Fatal(err)
	}
	token, err := line(id)
	if err != nil {
		t.Fatalf("the ID of a removed node: %v", err)
	}
	clear(names.published)
	if add(token); !slices.Equal(names.published[id+".nodes.example.test"], []string{"93.184.216.35"}) {
		t.Fatalf("the record of the new node: %v", names.published)
	}
}

// The nodes that ran before there were servers for them are shown, and keep running what they ran.
func TestTheNodesOfBeforeBecomeServers(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()+strings.Repeat("x", 25)
	other := region + "y"
	id := region[:34] + "-" // how the ID of a server in either begins
	for i, in := range []string{region, other} {
		f.exec(`INSERT INTO paperboat.operator_regions(id,display_name) VALUES($1,$1)`, in)
		relay := newFakeClaimNode(t, []string{"old relay", "newer relay"}[i], fakeRelay(in))
		relay.host = []string{"93.184.216.37", "93.184.216.38"}[i]
		f.service.DialAddress = func(context.Context, string) (string, error) { return relay.server.Listener.Addr().String(), nil }
		f.t.Cleanup(func() {
			f.forget(relay)
			f.exec(`DELETE FROM paperboat.selfhost_servers WHERE region=$1`, in)
			f.exec(`DELETE FROM paperboat.operator_regions WHERE id=$1`, in)
		})
		if _, err := f.service.Enroll(t.Context(), operator, EnrollRequest{Address: relay.host, Code: relay.code(), Scope: Scope{Kind: "global"}}, true); err != nil {
			t.Fatal(err)
		}
	}
	up, err := os.ReadFile("../db/migrations/995_global_servers_of_nodes.sql")
	if err != nil {
		t.Fatal(err)
	}
	statement, _, _ := strings.Cut(string(up), "-- +goose Down")
	statement = statement[strings.Index(statement, "WITH machines"):]
	for range 2 { // nothing left to do the second time
		f.exec(statement)
	}
	if second, found := f.globalNode(operator, id+"2"); !found || second.Name != "newer relay" || second.Region != other {
		t.Fatalf("the second old node: %+v", second)
	}
	v, found := f.globalNode(operator, id+"1")
	if !found || v.Name != "old relay" || v.Tunnels.On || !v.Relay.On || len(v.NodeIDs) != 1 {
		t.Fatalf("the old node: %+v", v)
	}
	run, err := f.service.serverRun(t.Context(), v.NodeIDs[0])
	if err != nil || run == nil || run.Tunnels || !run.Relay {
		t.Fatalf("it runs %+v %v", run, err)
	}
	on := true
	if _, err = f.service.ChangeServer(t.Context(), operator, Scope{}, v.ServerID, ServerChange{Tunnels: &on}, true); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "add it again") {
		t.Fatalf("a role it does not have: %v", err)
	}
}

// An install line run on a machine that is a node already: the same one again changes nothing, and a workspace's node never becomes one
// for everyone, nor the other way round.
func TestAnInstallLineOnANodeKeepsWhoItIsFor(t *testing.T) {
	f := newSharedFixture(t)
	ctx := t.Context()
	operator, region := f.operator(), f.globalRegion()
	line := func(id string) string {
		_, token, err := f.service.CreateJoin(ctx, operator, Scope{}, region, strings.TrimPrefix(id, region+"-"), "Rack", true)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	first, second := line(region+"-1"), line(region+"-2")
	if err := f.join(newServer(t, region), first); err != nil {
		t.Fatal(err)
	}
	v, _ := f.globalNode(operator, region+"-1")
	_, credential := f.credential(v.ServerID)
	if err := f.service.JoinNode(ctx, first, credential); err != nil {
		t.Errorf("the same line again: %v", err)
	}
	wantJoinError(t, f.service.JoinNode(ctx, second, credential), "join_refused")
	_, own := f.token("eu-8")
	wantJoinError(t, f.service.JoinNode(ctx, own, credential), "join_refused")

	// Also when nobody has the workspace's node any more.
	wantJoinError(t, f.service.JoinNode(ctx, second, f.credentialOfNodes), "join_refused")
	if err := f.service.RemoveServer(ctx, f.bob, Scope{}, f.server, false); err != nil {
		t.Fatal(err)
	}
	wantJoinError(t, f.service.JoinNode(ctx, second, f.credentialOfNodes), "join_refused")
	if _, err := f.service.GetServer(ctx, operator, Scope{}, f.server, true); !errors.Is(err, ErrServerNotFound) {
		t.Errorf("a workspace's node is one for everyone now: %v", err)
	}
}

// The names of the nodes for everyone are theirs: a workspace's node can neither take one nor keep a node from its own.
func TestAWorkspacesNodeTakesNoNameOfANodeForEveryone(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	f.region("Europe", "eu")
	f.service.Names = &NodeNames{DB: f.service.database, Domain: "nodes.example.test", Publisher: &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}}
	f.service.PortProbeDial = func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED }
	_, line, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, "1", "Rack 1", true)
	if err != nil {
		t.Fatal(err)
	}
	target, err := f.service.JoinTarget(t.Context(), line)
	if err != nil {
		t.Fatal(err)
	}
	own := newServer(t, "eu")
	address := own.host
	_, token := f.token("eu-1")
	for _, host := range []string{target.Node.EndpointHost, strings.ToUpper(target.Node.EndpointHost)} {
		own.host = host
		wantJoinError(t, f.join(own, token), "join_refused")
	}
	if f.installationCount(own) != 0 {
		t.Fatal("it was stored")
	}
	own.host = address
	if err = f.join(own, token); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET endpoint_host=$2 WHERE id IN (SELECT node_id FROM paperboat.selfhost_installations WHERE scope_id=$1)`, f.owner, target.Node.EndpointHost)
	node := newServer(t, region)
	node.host = target.Node.EndpointHost
	if err = f.join(node, line); err != nil {
		t.Fatalf("a workspace's node keeps it out: %v", err)
	}
}

// Without DNS names a node for everyone is known by its address: only the one it answers at, and only one node has it.
func TestANodeForEveryoneHasItsOwnAddress(t *testing.T) {
	f := newEnrollFixture(t)
	operator, region := f.operator(), f.globalRegion()
	line := func(id string) string {
		_, token, err := f.service.CreateJoin(t.Context(), operator, Scope{}, region, strings.TrimPrefix(id, region+"-"), "Rack", true)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	first, second := newServer(t, region), newServer(t, region)
	token := line(region + "-1")
	first.host = "93.184.216.37"
	if err := f.join(first, token); err == nil || !strings.Contains(err.Error(), "installed for something else") || f.installationCount(first) != 0 {
		t.Fatalf("under another node's address: %v", err)
	}
	first.host = ""
	if err := f.join(first, token); err != nil {
		t.Fatal(err)
	}
	if err := f.join(second, line(region+"-2")); !errors.Is(err, errAddressTaken) || f.installationCount(second) != 0 {
		t.Fatalf("two nodes at one address: %v", err)
	}
}
