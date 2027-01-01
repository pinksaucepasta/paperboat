package runtimeattachment

import (
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// A name under the shared tunnel domain is served by Paperboat's nodes only: a workspace's own nodes serve its tunnels at its own
// domains, never at the hidden name its DNS records point at (own-…), and the shared name is served again once the workspace is back on Paperboat's.
func TestSharedNamesAreNotServedOnOwnNodesOnPostgres(t *testing.T) {
	f, tunnel, _, _ := engineTunnelOnBothEdges(t)
	f.controlSession(t)
	route := "route_" + f.prefix
	shared := f.text(t, `SELECT match_hostname FROM tunnel_routes WHERE id=$1`, route)
	served := func(what string, want ...string) {
		t.Helper()
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, decision := range decisions {
			if strings.HasPrefix(decision.Binding.Hostname, "own-") {
				t.Fatalf("%s: the target of DNS records is served: %s", what, decision.Binding.Hostname)
			}
			if decision.Binding.RouteID == route {
				got = append(got, decision.Binding.Hostname)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: served at %v, want %v", what, got, want)
		}
	}
	served("Paperboat's nodes", shared)

	f.own(t, []string{"first-region", "second-region"}, f.node, f.backupNode)
	served("own nodes, no domain")
	custom := "app-" + strings.ReplaceAll(f.prefix, "_", "-") + ".example.test"
	workspace := testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), f.account, "", custom)
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$3,$4,$5,'exact',$1,$5,'managed','pending','ready','clear',$6)`, "domain_"+f.prefix, f.account, tunnel, route, custom, workspace)
	served("own nodes, a domain", custom)
	moving := "moving-" + strings.ReplaceAll(f.prefix, "_", "-") + ".tunnels.example.test"
	f.exec(t, `INSERT INTO tunnel_address_holds(hostname,tunnel_id,operation_id,kind,until) VALUES($1,$2,'op_move','incoming',now()+interval '1 minute')`, moving, tunnel)
	served("own nodes, while the shared name changes", custom)

	f.exec(t, `DELETE FROM selfhost_pool_policies WHERE scope_id=$1`, f.account)
	f.exec(t, `DELETE FROM workspace_edge_sets WHERE scope_id=$1`, f.account)
	f.exec(t, `DELETE FROM selfhost_installations WHERE scope_id=$1`, f.account)
	served("back on Paperboat's nodes", shared, moving, custom)
}
