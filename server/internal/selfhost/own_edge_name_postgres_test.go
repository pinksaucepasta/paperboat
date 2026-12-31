package selfhost

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/tunnelcert"
)

// A workspace's name lists its live edges of all regions: a new one once it is linked to the others, a draining, dead or removed one no
// longer, the last one always. The name itself never changes, and another workspace's edges never come into it.
func TestWorkspaceNameFollowsItsEdgesPostgres(t *testing.T) {
	f := newDrainFixture(t)
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}
	n := &NodeNames{DB: f.store, Domain: "nodes.example.test", Publisher: names, TunnelBaseDomain: "tunnels.example.test"}
	owner, stranger := f.user("ownname"), f.user("ownstranger")
	label := func(account string) (out string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT paperboat.own_workspace_label_v1('account',$1)`, account).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	host := label(owner) + ".tunnels.example.test"
	id := func(name string) string { return name + "_" + f.stamp }
	add := func(name, account, region, ip string) {
		f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host,tls_spki_sha256,public_ingress_ipv4,public_ingress_verified_at)
VALUES($1,'default','1.0','epoch','ready',true,now()+interval '10 minutes',$2,$1,ARRAY['edge'],ARRAY['http2','http3'],0,now(),now()+interval '1 hour',$1||'.host.example.test',decode(repeat('ab',32),'hex'),$3::inet,now())`, id(name), region, ip)
		f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'fixture',$1,'tunnel','account',$2,$1,true)`, id(name), account)
		f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'tunnel','self-hosted-only',ARRAY[$2]::text[])
ON CONFLICT(scope_kind,scope_id,capability) DO UPDATE SET installation_ids=selfhost_pool_policies.installation_ids||excluded.installation_ids`, account, id(name))
		t.Cleanup(func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, id(name))
			f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id(name))
		})
	}
	set := func(name, change string) {
		f.exec(`UPDATE paperboat.control_tunnel_nodes SET `+change+` WHERE id=$1`, id(name))
	}
	const linked, unlinked = `observation='{"forward":{"links":1}}'`, `observation='{"forward":{"links":0}}'`
	labels := map[string]string{owner: label(owner), stranger: label(stranger)} // the test's context is over when it cleans up
	t.Cleanup(func() {
		for account, name := range labels {
			f.exec(`DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, account)
			f.exec(`DELETE FROM paperboat.edge_dns_publications WHERE owner_id=$1`, regionNameOwner+name)
		}
	})
	// answers runs the leader's tick, records what it wrote as the provider does and checks what the name answers now.
	answers := func(what string, want ...string) {
		t.Helper()
		clear(names.reconciled)
		if err := n.Sync(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got, wrote := names.reconciled[host]; wrote {
			desired, _ := json.Marshal(append([]string{}, got...))
			f.exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,$3::jsonb,'[{"id":"r1"}]','verified',now(),now()) ON CONFLICT(hostname) DO UPDATE SET desired_addresses=excluded.desired_addresses`, host, regionNameOwner+label(owner), string(desired))
		}
		var raw []byte
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT coalesce((SELECT desired_addresses FROM paperboat.edge_dns_publications WHERE hostname=$1),'[]')`, host).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var got []string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: %s answers %v, want %v", what, host, got, want)
		}
	}

	add("a", owner, "r1", "192.0.2.1")
	add("x", stranger, "r1", "192.0.2.99")
	set("a", "public_ingress_verified_at=NULL")
	answers("no edge can be reached yet")
	set("a", "public_ingress_verified_at=now()")
	answers("the first edge", "192.0.2.1")
	add("b", owner, "r2", "192.0.2.2")
	set("b", unlinked)
	answers("a second one that is not linked yet", "192.0.2.1")
	set("b", linked)
	answers("once it is", "192.0.2.1", "192.0.2.2")
	add("c", owner, "r3", "192.0.2.3") // a third region: the machines use two, visitors come in on all
	set("c", linked)
	answers("a third region", "192.0.2.1", "192.0.2.2", "192.0.2.3")
	f.exec(`INSERT INTO paperboat.workspace_edge_sets(scope_kind,scope_id,mode,regions) VALUES('account',$1,'self-hosted-only',ARRAY['r1','r2'])`, owner)
	answers("the machines use the first two", "192.0.2.1", "192.0.2.2")
	f.exec(`UPDATE paperboat.workspace_edge_sets SET regions=ARRAY['r8','r9'] WHERE scope_id=$1`, owner)
	answers("the pair has no edge", "192.0.2.1", "192.0.2.2", "192.0.2.3")
	f.exec(`DELETE FROM paperboat.workspace_edge_sets WHERE scope_id=$1`, owner)
	set("b", unlinked)
	answers("an edge in the name loses its links", "192.0.2.1", "192.0.2.2", "192.0.2.3")
	set("a", "state='draining',ready=false,drain_deadline=now()+interval '10 minutes'")
	answers("one drains", "192.0.2.2", "192.0.2.3")
	set("c", "last_heartbeat_at=now()-interval '16 seconds'")
	answers("one dies", "192.0.2.2")
	set("b", "last_heartbeat_at=now()-interval '16 seconds'")
	answers("the last one dies and stays in the name", "192.0.2.2")
	set("c", "last_heartbeat_at=now()+interval '10 minutes'")
	answers("another is back", "192.0.2.3")
	f.exec(`UPDATE paperboat.selfhost_pool_policies SET installation_ids=ARRAY[$2]::text[] WHERE scope_id=$1`, owner, id("b"))
	set("b", "last_heartbeat_at=now()+interval '10 minutes'")
	answers("one is removed", "192.0.2.2")

	// more edges than an answer holds: every region keeps one
	for i := range tunnelcert.MaxDesiredAddressRecords + 2 {
		add(fmt.Sprintf("m%02d", i), owner, "r1", fmt.Sprintf("198.51.100.%d", i+1))
		set(fmt.Sprintf("m%02d", i), linked)
	}
	if err := n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := names.reconciled[host]; len(got) != tunnelcert.MaxDesiredAddressRecords || !slices.Contains(got, "192.0.2.2") {
		t.Fatalf("%d addresses %v, want %d with the only edge of its region", len(got), got, tunnelcert.MaxDesiredAddressRecords)
	}

	// With IPv6 too, which is an answer of its own: as many again, so two full regions are listed with both addresses.
	set("b", "public_ingress_ipv6='2001:db8::b'")
	for i := range tunnelcert.MaxDesiredAddressRecords + 2 {
		set(fmt.Sprintf("m%02d", i), fmt.Sprintf("public_ingress_ipv6='2001:db8::1:%d'", i+1))
	}
	if err := n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := names.reconciled[host]; len(got) != 2*tunnelcert.MaxDesiredAddressRecords || !slices.Contains(got, "192.0.2.2") || !slices.Contains(got, "2001:db8::b") {
		t.Fatalf("%d addresses %v, want %d of each kind with both of the only edge of its region", len(got), got, tunnelcert.MaxDesiredAddressRecords)
	}
	var region string
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT paperboat.tunnel_region_label_v1('account',$1,'r1',true)||'.tunnels.example.test'`, owner).Scan(&region); err != nil {
		t.Fatal(err)
	}
	if got := names.reconciled[region]; len(got) != 2*tunnelcert.MaxDesiredAddressRecords || !slices.IsSorted(got) {
		t.Fatalf("the region's name has %d addresses %v, want %d of each kind in order", len(got), got, tunnelcert.MaxDesiredAddressRecords)
	}

	// no tunnel can have the name, and a region's label is never one
	var reserved bool
	if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT paperboat.tunnel_region_label_reserved_v1($1) AND paperboat.own_workspace_label_v1('team',$2)<>$1 AND paperboat.own_workspace_label_v1('account',$3)<>$1`, label(owner), owner, stranger).Scan(&reserved); err != nil || !reserved {
		t.Fatalf("the name can be taken: %v %v", reserved, err)
	}
}
