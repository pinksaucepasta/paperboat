package runtimeattachment

import (
	"slices"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// An edge on a Paperboat (global) node whose carrier-tunnel name is published lists the tunnel after h2 and h3, so a
// machine behind a TLS-inspecting firewall can reach it over HTTPS; any other edge, and a withdrawn name, list only h2
// and h3. (An edge that is no global node, even on a host of the same first label: TestNodeTunnelNamesPostgres.)
func TestAttachListsTheEdgeCarrierTunnelOnPostgres(t *testing.T) {
	f := newAgentFixture(t, "carriertunnel")
	label := "first-region-" + f.prefix[len(f.prefix)-12:]
	tunnelHost, err := carriertunnel.Host(label, "runtime.example.test")
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET endpoint_host=$2 WHERE id IN ($1,$3)`, f.node, label+".nodes.example.test", f.backupNode)
	f.manage(t, f.node) // a global installation: a managed node of an enabled region, which serves with verified ingress
	f.exec(t, `UPDATE control_tunnel_nodes SET public_ingress_ipv4='192.0.2.1',public_ingress_verified_at=now() WHERE id=$1`, f.node)
	f.exec(t, `INSERT INTO edge_dns_publications(hostname,owner_id,resource_generation,readiness_version,observed_at,publication_generation,desired_addresses,state,created_at,updated_at)
VALUES($1,$2,1,'test',now(),1,'["192.0.2.1"]','verified',now(),now())`, tunnelHost, "selfhost_node_tunnel:"+label)
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM edge_dns_publications WHERE hostname=$1`, tunnelHost)
	})
	a, err := f.service.Attach(f.ctx, f.proof, f.request)
	if err != nil {
		t.Fatal(err)
	}
	tunnel, err := carriertunnel.URL(tunnelHost, carriertunnel.TargetEdge)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, admission := range append([]runtimewire.Admission{a.Admission}, a.More...) {
		got[admission.Binding.EdgeNodeID] = admission.EdgeEndpoints
	}
	if a.Backup != nil {
		got[a.Backup.Binding.EdgeNodeID] = a.Backup.EdgeEndpoints
	}
	if want := []string{"h2://edge.example.test:7272", "h3://edge.example.test:7273", tunnel}; !slices.Equal(got[f.node], want) {
		t.Fatalf("published edge endpoints %v, want %v", got[f.node], want)
	}
	for node, endpoints := range got {
		if node != f.node && len(endpoints) != 2 {
			t.Fatalf("edge %s without a published tunnel name lists %v", node, endpoints)
		}
	}
	// Withdrawn (the node removed, the record still deleting): no tunnel.
	f.exec(t, `UPDATE edge_dns_publications SET desired_addresses='[]' WHERE hostname=$1`, tunnelHost)
	if a, err = f.service.Attach(f.ctx, f.proof, f.request); err != nil {
		t.Fatal(err)
	}
	for _, admission := range append([]runtimewire.Admission{a.Admission}, a.More...) {
		if admission.Binding.EdgeNodeID == f.node && len(admission.EdgeEndpoints) != 2 {
			t.Fatalf("withdrawn tunnel still listed: %v", admission.EdgeEndpoints)
		}
	}
}
