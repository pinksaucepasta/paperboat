package selfhost

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/retention"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

type recordedNames struct {
	published, reconciled map[string][]string
	err                   error
}

func (r *recordedNames) Publish(_ context.Context, d tunnelcert.DesiredAddressPublication) error {
	if r.err == nil {
		r.published[d.Hostname] = d.Addresses
	}
	return r.err
}

func (r *recordedNames) Reconcile(_ context.Context, d tunnelcert.DesiredAddressPublication) error {
	r.reconciled[d.Hostname] = d.Addresses
	return nil
}

// A global node installed as <region>-<label>.<domain> gets A and AAAA records before it is claimed, and only once every
// required port answers on IPv4 and IPv6; a wrong name, a missing IPv6 or a closed port refuses it; a customer's node is
// never named; a removed node's records are withdrawn.
func TestGlobalNodeRecordsBeforeClaimPostgres(t *testing.T) {
	f := newEnrollExpectFixture(t)
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}, err: errors.New("provider down")}
	f.service.Names = &NodeNames{DB: f.service.database, Domain: "nodes.example.test", Publisher: names}
	const v6 = "2a01:4f9:c010::1"
	var dropped atomic.Value // "port/proto/family" the fake firewall drops
	dropped.Store("")
	f.service.PortProbeDial = func(_ context.Context, network, address string) (net.Conn, error) {
		host, port, _ := net.SplitHostPort(address)
		family := "ipv4"
		if strings.Contains(host, ":") {
			family = "ipv6"
		}
		if dropped.Load() == port+"/"+network+"/"+family {
			return nil, context.DeadlineExceeded
		}
		return nil, syscall.ECONNREFUSED // the host answered: nothing listens yet, the firewall is open
	}
	global := Scope{Kind: "global"}
	enroll := func(node *fakeClaimNode, scope Scope, address string) ([]Installation, error) {
		f.service.DialAddress = func(context.Context, string) (string, error) { return node.server.Listener.Addr().String(), nil }
		listed, err := f.service.Enroll(t.Context(), f.owner, EnrollRequest{Address: address, Code: node.code(), Scope: scope}, scope == global)
		var installs []Installation
		for _, i := range listed {
			if i.Name != node.name {
				continue
			}
			installs = append(installs, i)
			t.Cleanup(func() {
				f.exec(`DELETE FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1`, i.NodeID)
				f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, i.InstallationID)
				f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, i.NodeID)
			})
		}
		return installs, err
	}
	f.exec(`INSERT INTO paperboat.selfhost_regions(scope_kind,scope_id,slug,display_name) VALUES('account',$1,'nodenames','nodenames') ON CONFLICT DO NOTHING`, f.owner)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.operator_regions WHERE id='nodenames'`) })
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.selfhost_regions WHERE scope_id=$1`, f.owner) })
	const name = "nodenames-helsinki-1.nodes.example.test"
	node := newFakeClaimNode(t, "named", fakeEdge("nodenames"))
	node.host = "helsinki-1.nodes.example.test" // no region prefix
	if _, err := enroll(node, global, "93.184.216.35"); !errors.Is(err, ErrNodeName) || node.claims.Load() != 0 {
		t.Fatalf("a node not named <region>-<label>: %v, %d claims", err, node.claims.Load())
	}
	node.host = name
	// IPv6 is optional: without one only IPv4 is checked, and the IPv6 family is one "none" row.
	checks, err := f.service.CheckPorts(t.Context(), f.owner, EnrollRequest{Address: "93.184.216.35", Code: node.code(), Scope: global}, true)
	if err != nil || len(checks) != 6 || checks[5] != (PortCheck{Family: "ipv6", Reachable: true, Detail: "none"}) {
		t.Fatalf("check without IPv6: %+v %v", checks, err)
	}
	node.ipv6 = v6
	dropped.Store("443/udp/ipv6")
	checks, err = f.service.CheckPorts(t.Context(), f.owner, EnrollRequest{Address: "93.184.216.35", Code: node.code(), Scope: global}, true)
	if err != nil || len(checks) != 10 {
		t.Fatalf("check: %d checks, %v", len(checks), err)
	}
	if _, err = enroll(node, global, "93.184.216.35"); err == nil || !strings.Contains(err.Error(), "443/udp over ipv6 (timeout)") || node.claims.Load() != 0 {
		t.Fatalf("a closed port did not block go-live: %v", err)
	}
	dropped.Store("")
	if _, err = enroll(node, global, "93.184.216.35"); err == nil || node.claims.Load() != 0 {
		t.Fatalf("the node was claimed (%d) without its record: %v", node.claims.Load(), err)
	}
	names.err = nil
	installs, err := enroll(node, global, "93.184.216.35")
	if err != nil || len(installs) != 1 {
		t.Fatalf("enroll: %+v %v", installs, err)
	}
	if installs[0].EndpointHost != name || !slices.Equal(names.published[name], []string{v6, "93.184.216.35"}) {
		t.Fatalf("endpoint %q, published %v", installs[0].EndpointHost, names.published)
	}
	// Paired again at another address: same name, new record, ingress to be verified again.
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET public_ingress_ipv4='93.184.216.35',public_ingress_verified_at=now() WHERE id=$1`, installs[0].NodeID)
	if _, err = enroll(node, global, "93.184.216.36"); err != nil || !slices.Equal(names.published[name], []string{v6, "93.184.216.36"}) {
		t.Fatalf("moved: %v %v", names.published, err)
	}
	var verified sql.NullTime
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT public_ingress_verified_at FROM paperboat.control_tunnel_nodes WHERE id=$1`, installs[0].NodeID).Scan(&verified); err != nil || verified.Valid {
		t.Fatalf("the old address's verification was kept: %v %v", verified, err)
	}
	if err = f.service.Names.Sync(t.Context()); err != nil || !slices.Equal(names.reconciled[name], []string{v6, "93.184.216.36"}) {
		t.Fatalf("sync: %v %v", names.reconciled, err)
	}
	f.exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,state,created_at,updated_at) VALUES($1,$2,1,'test',now(),1,$3,'verified',now(),now())`, name, nodeNamePublication(name, nil, f.service.now()).Owner, `["`+v6+`","93.184.216.36"]`)
	t.Cleanup(func() { f.exec(`DELETE FROM paperboat.edge_dns_publications WHERE hostname=$1`, name) })
	clear(names.reconciled)
	if err = f.service.Names.Sync(t.Context()); err != nil || len(names.reconciled) != 0 {
		t.Fatalf("a published name was written again: %v %v", names.reconciled, err)
	}
	if err = f.service.RemoveScoped(t.Context(), f.owner, installs[0].InstallationID, true); err != nil {
		t.Fatal(err)
	}
	var host, addresses string
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT metadata->>'endpoint_host',metadata->>'dns_addresses' FROM paperboat.audit_events WHERE event_type='selfhost.installation_removed' AND resource_id=$1 AND actor_user_id=$2 AND metadata->>'node_id'=$3 AND metadata->>'name'='named' AND activity_workspace_id IS NULL`, installs[0].InstallationID, f.owner, installs[0].NodeID).Scan(&host, &addresses); err != nil || host != name || addresses != `["`+v6+`", "93.184.216.36"]` {
		t.Fatalf("removal audit: %q %q %v", host, addresses, err)
	}
	if err = f.service.Names.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if addresses, ok := names.reconciled[name]; !ok || len(addresses) != 0 {
		t.Fatalf("a removed node's name was not withdrawn: %v", names.reconciled)
	}
	// The provider confirmed the withdrawal: the row is deleted, not kept.
	f.exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses='[]',provider_records='[]',state='verified' WHERE hostname=$1`, name)
	if err = f.service.Names.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.edge_dns_publications WHERE hostname=$1`, name).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a withdrawn name's row was kept: %d %v", left, err)
	}
	// With its name gone, retention hard-deletes the removed node, its installation and its usage keys.
	f.exec(`UPDATE paperboat.control_tunnel_nodes SET updated_at=now()-interval '2 hours' WHERE id=$1`, installs[0].NodeID)
	if _, err = retention.Run(t.Context(), f.service.database, config.Default().Retention); err != nil {
		t.Fatal(err)
	}
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM paperboat.control_tunnel_nodes WHERE id=$1)+(SELECT count(*) FROM paperboat.selfhost_installations WHERE node_id=$1)+(SELECT count(*) FROM paperboat.control_usage_verification_keys WHERE edge_node_id=$1)`, installs[0].NodeID).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the removed node left %d rows: %v", left, err)
	}
	// A node without IPv6 goes live with an A record only.
	v4only := newFakeClaimNode(t, "v4only", fakeEdge("nodenames"))
	v4only.host = name
	if _, err = enroll(v4only, global, "93.184.216.38"); err != nil || !slices.Equal(names.published[name], []string{"93.184.216.38"}) {
		t.Fatalf("IPv4-only node: %v %v", names.published[name], err)
	}
	// Re-enrolled without its IPv6 the node's stale AAAA is withdrawn: the name is published and reconciled as A only.
	v4only.ipv6 = v6
	if _, err = enroll(v4only, global, "93.184.216.39"); err != nil || !slices.Equal(names.published[name], []string{v6, "93.184.216.39"}) {
		t.Fatalf("node enrolled with IPv6: %v %v", names.published[name], err)
	}
	v4only.ipv6 = ""
	clear(names.reconciled)
	if _, err = enroll(v4only, global, "93.184.216.40"); err != nil || !slices.Equal(names.published[name], []string{"93.184.216.40"}) {
		t.Fatalf("re-enrolled without IPv6, published %v: %v", names.published[name], err)
	}
	if err = f.service.Names.Sync(t.Context()); err != nil || !slices.Equal(names.reconciled[name], []string{"93.184.216.40"}) {
		t.Fatalf("a stale AAAA was kept: %v %v", names.reconciled, err)
	}
	// A reported IPv6 that is not public (a ULA) is ignored, not an error: A only, and the check says which address and why.
	v4only.ipv6 = "fd00::1"
	f.service.AllowPrivateIngress() // staging allows private ingress; a ULA still never gets a record (Cloudflare refuses fc00::/7)
	checks, err = f.service.CheckPorts(t.Context(), f.owner, EnrollRequest{Address: "93.184.216.41", Code: v4only.code(), Scope: global}, true)
	if last := checks[len(checks)-1]; err != nil || last != (PortCheck{Family: "ipv6", Reachable: true, Detail: "none (reported fd00::1 is not a public address)"}) {
		t.Fatalf("check with a private IPv6: %+v %v", checks, err)
	}
	replaced, err := enroll(v4only, global, "93.184.216.41")
	if err != nil || len(replaced) != 1 || !slices.Equal(names.published[name], []string{"93.184.216.41"}) {
		t.Fatalf("node with a private IPv6: %v %v", names.published[name], err)
	}
	// Reinstalled under the same name (a new key, the old node never removed). The name has a verified publication: at
	// no point does Sync want it empty.
	f.exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,state,created_at,updated_at) VALUES($1,$2,1,'test',now(),1,'["93.184.216.41"]','verified',now(),now())`, name, nodeNamePublication(name, nil, f.service.now()).Owner)
	state := func(id string) (s string) {
		if err := f.service.database.SQL().QueryRowContext(t.Context(), `SELECT state FROM paperboat.selfhost_installations WHERE id=$1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	syncs := func(want ...string) {
		clear(names.reconciled)
		if err := f.service.Names.Sync(t.Context()); err != nil || !slices.Equal(names.reconciled[name], want) {
			t.Errorf("sync wrote %v for %s, want %v: %v", names.reconciled, name, want, err)
		}
		f.exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses=$2::jsonb WHERE hostname=$1`, name, `["`+strings.Join(want, `","`)+`"]`)
	}
	// A reinstall that fails before its claim leaves the old node serving: the new installation is dropped and the
	// name goes back to the old addresses, never empty.
	failed := newFakeClaimNode(t, "failed", fakeEdge("nodenames"))
	failed.host = name
	f.service.Names.Served = func(context.Context, string, []string) error {
		syncs("93.184.216.44") // mid-enrolment the newest node's addresses, as Enroll published them
		return ErrIngress
	}
	if _, err = enroll(failed, global, "93.184.216.44"); !errors.Is(err, ErrIngress) || failed.claims.Load() != 0 || state(replaced[0].InstallationID) != "active" {
		t.Fatalf("failed reinstall: %v, old node %s", err, state(replaced[0].InstallationID))
	}
	left = 0
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT count(*) FROM paperboat.selfhost_installations WHERE name='failed'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the failed reinstall left %d installations: %v", left, err)
	}
	syncs("93.184.216.41")
	twin := newFakeClaimNode(t, "twin", fakeEdge("nodenames"))
	twin.host, twin.ipv6 = name, v6
	f.service.Names.Served = func(context.Context, string, []string) error {
		if state(replaced[0].InstallationID) != "active" {
			t.Errorf("the old node was removed before the new one's claim")
		}
		syncs(v6, "93.184.216.42")
		return nil
	}
	twins, err := enroll(twin, global, "93.184.216.42")
	f.service.Names.Served = nil
	if err != nil || len(twins) != 1 || twin.claims.Load() != 1 || !slices.Equal(names.published[name], []string{v6, "93.184.216.42"}) || state(replaced[0].InstallationID) != "removed" {
		t.Fatalf("reinstall under the same name: %v %v", names.published[name], err)
	}
	f.exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses='["93.184.216.41"]' WHERE hostname=$1`, name)
	syncs(v6, "93.184.216.42") // with the old node gone the name is wanted as the new node's
	// An unclaimed node past the claim window (its server stopped mid-enrolment) never outranks the claimed one, and
	// the next enrolment of the name deletes it.
	stale := newFakeClaimNode(t, "stale", fakeEdge("nodenames"))
	stale.host = name
	f.exec(`UPDATE paperboat.selfhost_installations SET created_at=now()-interval '10 minutes' WHERE id=$1`, twins[0].InstallationID)
	f.service.Names.Served = func(context.Context, string, []string) error {
		// Abandoned: older than the claimed node's row is not, and out of its own enrolment's cleanup (another claim).
		f.exec(`UPDATE paperboat.selfhost_installations SET created_at=now()-interval '5 minutes',claim_id='claim_abandoned' WHERE name='stale'`)
		f.exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses='["192.0.2.1"]' WHERE hostname=$1`, name)
		syncs(v6, "93.184.216.42")
		return ErrIngress
	}
	if _, err = enroll(stale, global, "93.184.216.45"); !errors.Is(err, ErrIngress) || state(twins[0].InstallationID) != "active" {
		t.Fatalf("abandoned enrolment: %v", err)
	}
	f.service.Names.Served = nil
	// A workspace's own server holding the name is never replaced by an operator's enrolment.
	f.exec(`UPDATE paperboat.selfhost_installations SET scope_kind='account',scope_id=$2 WHERE id=$1`, twins[0].InstallationID, f.owner)
	third := newFakeClaimNode(t, "third", fakeEdge("nodenames"))
	third.host = name
	if _, err = enroll(third, global, "93.184.216.43"); !errors.Is(err, ErrNodeNameTaken) || third.claims.Load() != 0 {
		t.Fatalf("an operator enrolment replaced a workspace's server: %v", err)
	}
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM paperboat.selfhost_installations WHERE name='stale')+(SELECT count(*) FROM paperboat.control_tunnel_nodes WHERE endpoint_host=$1 AND id NOT IN (SELECT node_id FROM paperboat.selfhost_installations))`, name).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the next enrolment of the name kept %d rows of the abandoned one: %v", left, err)
	}
	f.exec(`UPDATE paperboat.selfhost_installations SET state='removed' WHERE id=$1`, twins[0].InstallationID)
	customer := newFakeClaimNode(t, "customer-host", fakeRelay("nodenames"))
	installs, err = enroll(customer, Scope{Kind: "account", ID: f.owner}, "93.184.216.35")
	if err != nil || len(installs) != 1 || installs[0].EndpointHost != "93.184.216.35" {
		t.Fatalf("a customer's node was named: %+v %v", installs, err)
	}
	// Its removal shows in the account's activity feed; the global node's removal stays out of every workspace feed.
	if err = f.service.RemoveScoped(t.Context(), f.owner, installs[0].InstallationID, false); err != nil {
		t.Fatal(err)
	}
	var workspace, target sql.NullString
	if err = f.service.database.SQL().QueryRowContext(t.Context(), `SELECT activity_workspace_id,activity_target_name FROM paperboat.audit_events WHERE event_type='selfhost.installation_removed' AND resource_id=$1`, installs[0].InstallationID).Scan(&workspace, &target); err != nil || workspace.String != "personal:"+f.owner || target.String != "customer-host" {
		t.Fatalf("customer removal activity: %v %v %v", workspace, target, err)
	}
}

func TestNodeName(t *testing.T) {
	n := &NodeNames{Domain: "nodes.example.test"}
	if got := n.NodeName("europe", "helsinki-1"); got != "europe-helsinki-1.nodes.example.test" {
		t.Fatal(got)
	}
	for host, want := range map[string]bool{
		"europe-helsinki-1.nodes.example.test": true, "europe-x.nodes.example.test": true,
		"helsinki-1.nodes.example.test": false, "europe-.nodes.example.test": false, "europe-helsinki-.nodes.example.test": false,
		"europe-Helsinki.nodes.example.test": false, "europe-a.b.nodes.example.test": false, "europe-a.other.test": false,
		"europe-" + strings.Repeat("a", 56) + ".nodes.example.test": true, "europe-" + strings.Repeat("a", 57) + ".nodes.example.test": false,
	} {
		if got := n.ownName(host, "europe"); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
}
