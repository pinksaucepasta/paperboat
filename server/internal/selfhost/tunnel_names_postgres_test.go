package selfhost

import (
	"context"
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
)

// A global node that runs an edge gets its carrier-tunnel name (carriertunnel.Host) at its own addresses, and the relay
// on the same host finds it; a relay-only node gets none; the edge DNS withdrawal loop leaves the name alone; a removed
// edge's name is withdrawn and, once the withdrawal is verified, its row deleted.
func TestNodeTunnelNamesPostgres(t *testing.T) {
	f := newDrainFixture(t)
	names := &recordedNames{published: map[string][]string{}, reconciled: map[string][]string{}}
	n := &NodeNames{DB: f.store, Domain: "nodes.example.test", RuntimeBaseDomain: "runtime.example.test", Publisher: names}
	edgeLabel, relayLabel := "tunnelnames-"+f.stamp[:8]+"-1", "tunnelnames-"+f.stamp[:8]+"-2"
	node := func(id, label, capability, key string) {
		f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host)
VALUES($1,'default','1.0','epoch','ready',true,now(),'tunnelnames',$1,ARRAY[CASE $3 WHEN 'tunnel' THEN 'edge' ELSE $3 END],ARRAY[CASE $3 WHEN 'tunnel' THEN 'http2' ELSE 'derp_quic' END],0,now(),now()+interval '1 hour',$2||'.nodes.example.test')`, id, label, capability)
		f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete,endpoint_addresses)
VALUES($1,$1,decode(md5($2)||md5($2),'hex'),decode(md5($1)||md5($1),'hex'),'fixture',$1,$3,'global','global',$1,true,ARRAY['192.0.2.10'])`, id, key, capability)
		t.Cleanup(func() {
			f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, id)
			f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, id)
		})
	}
	edge, relay, relayOnly := "tn_edge_"+f.stamp, "tn_relay_"+f.stamp, "tn_relayonly_"+f.stamp
	node(edge, edgeLabel, "tunnel", edge)
	node(relay, edgeLabel, "relay", edge) // the same pbh installation: one key, one host
	node(relayOnly, relayLabel, "relay", relayOnly)
	edgeHost, err := carriertunnel.Host(edgeLabel, n.RuntimeBaseDomain)
	if err != nil {
		t.Fatal(err)
	}
	relayHost, _ := carriertunnel.Host(relayLabel, n.RuntimeBaseDomain)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.edge_dns_publications WHERE hostname IN ($1,$2)`, edgeHost, relayHost)
	})
	if err = n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, ok := names.reconciled[edgeHost]; !ok || !slices.Equal(got, []string{"192.0.2.10"}) {
		t.Fatalf("the edge's tunnel name was not published: %v", names.reconciled)
	}
	if _, ok := names.reconciled[relayHost]; ok {
		t.Fatalf("a relay-only node got a tunnel name: %v", names.reconciled)
	}
	tunnelHost := func(id string) (host string) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(t.Context(), `SELECT `+TunnelHostSQL("n")+` FROM paperboat.control_tunnel_nodes n WHERE n.id=$1`, id).Scan(&host); err != nil {
			t.Fatal(err)
		}
		return host
	}
	if h := tunnelHost(edge); h != "" {
		t.Fatalf("a name not yet served was handed out: %q", h)
	}
	// The provider holds it and DNS serves it (what tunnelcert's Reconcile records).
	owner := tunnelNameOwner + edgeLabel
	f.exec(`INSERT INTO paperboat.edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,provider_records,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,'["192.0.2.10"]','[{"id":"r1"}]','verified',now(),now())`, edgeHost, owner)
	if h, r, o := tunnelHost(edge), tunnelHost(relay), tunnelHost(relayOnly); h != edgeHost || r != edgeHost || o != "" {
		t.Fatalf("tunnel hosts: edge %q, its relay %q, relay-only %q", h, r, o)
	}
	// A customer's edge on a host of the same first label is no Paperboat node: it never gets the name.
	customer := "tn_customer_" + f.stamp
	f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready,last_heartbeat_at,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,endpoint_host)
VALUES($1,'default','1.0','epoch','ready',true,now(),'tunnelnames',$1,ARRAY['edge'],ARRAY['http2'],0,now(),now()+interval '1 hour',$2||'.customer.example.test')`, customer, edgeLabel)
	f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete)
VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'fixture',$1,'tunnel','account',$1,$1,true)`, customer)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.selfhost_installations WHERE id=$1`, customer)
		f.exec(`DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, customer)
	})
	if h := tunnelHost(customer); h != "" {
		t.Fatalf("a customer's edge got a Paperboat node's tunnel name: %q", h)
	}
	clear(names.reconciled)
	if err = n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok := names.reconciled[edgeHost]; ok {
		t.Fatal("a served tunnel name was written again")
	}
	owners, err := f.store.Queries().ListEdgeDNSPublicationResourcesV1(t.Context(), dbsqlc.ListEdgeDNSPublicationResourcesV1Params{AfterID: tunnelNameOwner, BatchSize: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range owners {
		if o.ID == owner {
			t.Fatal("the edge DNS withdrawal loop would withdraw a node's tunnel name")
		}
	}
	// The edge is removed: its name is withdrawn and no longer handed out, then its row goes once the provider confirms.
	f.exec(`UPDATE paperboat.selfhost_installations SET state='removed' WHERE id=$1`, edge)
	if h := tunnelHost(relay); h != "" {
		t.Fatalf("the relay still points at its removed edge's tunnel: %q", h)
	}
	if err = n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, ok := names.reconciled[edgeHost]; !ok || len(got) != 0 {
		t.Fatalf("a removed edge's tunnel name was not withdrawn: %v", names.reconciled)
	}
	f.exec(`UPDATE paperboat.edge_dns_publications SET desired_addresses='[]',provider_records='[]',state='verified' WHERE hostname=$1`, edgeHost)
	if err = n.Sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err = f.store.SQL().QueryRowContext(context.Background(), `SELECT count(*) FROM paperboat.edge_dns_publications WHERE hostname=$1`, edgeHost).Scan(&left); err != nil || left != 0 {
		t.Fatalf("a withdrawn tunnel name's row was kept: %d %v", left, err)
	}
}
