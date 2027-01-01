package runtimeattachment

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/endpoints"
	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// Whatever a route row says, no edge gets it at a name its tunnel does not hold, nor with a path the edge refuses its
// whole snapshot over. A name under the tunnel's own domain is published the moment it is bound to the tunnel.
func TestStoredRouteIsPublishedOnlyAtItsTunnelsOwnNamesOnPostgres(t *testing.T) {
	f, tunnel, _, _ := engineTunnelOnBothEdges(t)
	f.controlSession(t)
	route := "route_" + f.prefix
	// published is the names at which the edge would serve the route: in its route snapshot, and in its ingress authority.
	published := func() (snapshot, ingress string) {
		t.Helper()
		rows, err := controlplane.NewEdgeService(f.database, "").ListTunnelEdgeRouteAssignmentsForNodeV1(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.RouteID == route {
				snapshot += row.PublicHost
			}
		}
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		for _, decision := range decisions {
			if decision.Binding.RouteID == route {
				ingress += decision.Binding.Hostname
			}
		}
		return snapshot, ingress
	}
	expect := func(what, want string) {
		t.Helper()
		if snapshot, ingress := published(); snapshot != want || ingress != want {
			t.Errorf("%s: snapshot at %q, ingress at %q, want %q", what, snapshot, ingress, want)
		}
	}
	var own string
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT match_hostname FROM tunnel_routes WHERE id=$1`, route).Scan(&own); err != nil {
		t.Fatal(err)
	}
	expect("its own address", own)

	custom := "app-" + strings.ReplaceAll(f.prefix, "_", "-") + ".example.test"
	for what, match := range map[string][2]string{
		"another tunnel's address": {"managed", "00000000-0000-4000-8000-000000000001.tunnels.example.test"},
		"our own API":              {"managed", "api.example.test"},
		"somebody's domain":        {"exact", custom},
	} {
		f.exec(t, `UPDATE tunnel_routes SET match_type=$2,match_hostname=$3 WHERE id=$1`, route, match[0], match[1])
		expect(what, "")
	}

	// The last state of a new custom route: exact, and not bound yet. Binding publishes it, losing the domain takes it away.
	f.exec(t, `UPDATE tunnel_routes SET match_type='exact',match_hostname=$2 WHERE id=$1`, route, custom)
	workspace := testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), f.account, "", custom)
	expect("a domain of the workspace that is not bound to the tunnel", "")
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$3,$4,$5,'exact',$1,$5,'managed','pending','ready','clear',$6)`, "domain_"+f.prefix, f.account, tunnel, route, custom, workspace)
	expect("the domain bound to the tunnel", custom)
	f.exec(t, `UPDATE workspace_domains SET ownership_state='failed' WHERE id=$1`, workspace)
	expect("a domain whose ownership lapsed", "")

	// A wildcard is one publication, and a restricted lookup at a name one label under it is bound to that name.
	f.exec(t, `UPDATE workspace_domains SET ownership_state='verified' WHERE id=$1`, workspace)
	f.exec(t, `UPDATE tunnel_domains SET hostname='*.'||hostname,match_type='one_label_wildcard' WHERE id=$1`, "domain_"+f.prefix)
	f.exec(t, `UPDATE tunnel_routes SET match_type='one_label_wildcard',match_hostname=NULL,wildcard_suffix=$2 WHERE id=$1`, route, custom)
	if _, ingress := published(); ingress != "*."+custom {
		t.Errorf("a wildcard: ingress at %q, want %q", ingress, "*."+custom)
	}
	source := ingressprojection.SQLIngressSource{DB: f.database, ReadOnly: true}
	if got, err := source.NavigationGatedRoute(f.ctx, f.node, f.edge.ProcessEpoch, route, "app."+custom); err != nil || got.Binding.Hostname != "app."+custom {
		t.Errorf("a name under the wildcard = %q, %v", got.Binding.Hostname, err)
	}
	for _, host := range []string{custom, "a.b." + custom} {
		if _, err := source.NavigationGatedRoute(f.ctx, f.node, f.edge.ProcessEpoch, route, host); err == nil {
			t.Errorf("%s is served by the wildcard", host)
		}
	}
	f.exec(t, `UPDATE tunnel_routes SET match_type='exact',match_hostname=$2,wildcard_suffix=NULL WHERE id=$1`, route, custom)
	f.exec(t, `UPDATE workspace_domains SET ownership_state='failed' WHERE id=$1`, workspace)

	for _, prefix := range []string{"//", "/a//b", "/.", "/a/../b", "/a/..", "/a?b", "/a#b", "/a\nb"} {
		f.exec(t, `UPDATE tunnel_routes SET match_type='managed',match_hostname=$2,path_prefix=$3 WHERE id=$1`, route, own, prefix)
		expect("a stored path "+prefix, "")
	}
	f.exec(t, `UPDATE tunnel_routes SET path_prefix='/a/..b' WHERE id=$1`, route)
	expect("a good path", own)

	// A second route whose domain is not bound costs only itself: the first is served, and the tunnel stays ready.
	f.exec(t, `INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,created_by_actor_id,updated_by_actor_id) VALUES($1,$2,'unbound',1,'http','exact',$3,'http','127.0.0.1:3001','not_applicable',$4,$4)`, "route_unbound_"+f.prefix, tunnel, "unbound."+custom, f.account)
	if err := f.database.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		return endpoints.SyncAgentTunnelTx(ctx, tx, f.machine, tunnel)
	}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE control_tunnel_nodes SET carriers_reported_at=now() WHERE id IN ($1,$2)`, f.node, f.backupNode)
	f.exec(t, `UPDATE endpoint_edge_assignments SET observed_ready=true WHERE route_id=$1 AND desired='active'`, route)
	expect("beside a route with no name yet", own)
	if err := tunnelv1.RefreshHealth(f.ctx, f.database.Pool(), f.account, []string{tunnel}, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	var health string
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT summary_code FROM tunnels WHERE id=$1`, tunnel).Scan(&health); err != nil || health != "ready" {
		t.Errorf("tunnel health beside a route with no name yet = %q, %v, want ready", health, err)
	}
}
