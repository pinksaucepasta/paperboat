package runtimeattachment

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
)

// Several routes (paths) share a hostname that is bound to one of them. When that one is disabled, deleted or moved to
// another name, the others stay published and the edge still finds the hostname's certificate, through one of them.
func TestSharedHostnameKeepsItsCertificateWhenItsRouteLeavesOnPostgres(t *testing.T) {
	f, tunnel, _, repo := engineTunnelOnBothEdges(t)
	f.controlSession(t)
	first := "route_" + f.prefix
	custom := "shared-" + strings.ReplaceAll(f.prefix, "_", "-") + ".example.test"
	workspace := testutil.VerifiedWorkspaceDomain(t, f.database.SQL(), f.account, "", custom)
	f.exec(t, `INSERT INTO tunnel_domains(id,account_id,tunnel_id,route_id,hostname,match_type,ownership_challenge_reference,dns_target,certificate_strategy,certificate_state,certificate_reference,certificate_expires_at,caa_state,conflict_state,workspace_domain_id)
VALUES($1,$2,$3,$4,$5,'exact',$1,$5,'managed','ready','reference',now()+interval '60 days','ready','clear',$6)`, "domain_"+f.prefix, f.account, tunnel, first, custom, workspace)

	step := 0
	record := func(route string) tunnelv1.RouteRecord {
		step++
		key := fmt.Sprintf("share_%d_%s", step, f.prefix)
		out := tunnelv1.RouteRecord{RouteID: route, TunnelID: tunnel, AccountID: f.account, OperationID: "op_" + key, AuditEventID: "aud_" + key, IdempotencyKey: key,
			RequestHash: sha256.Sum256([]byte(key)), ActorID: f.account, AuditActorID: f.account, ActorType: "user", RequestID: "req_" + key, CorrelationID: "corr_" + key, Now: time.Now().UTC()}
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT coalesce((SELECT generation FROM tunnel_routes WHERE id=$1),0)`, route).Scan(&out.ExpectedGeneration); err != nil {
			t.Fatal(err)
		}
		return out
	}
	add := func(name string) string {
		t.Helper()
		in := record("route_" + name + "_" + f.prefix)
		in.Name, in.Protocol, in.MatchType, in.DesiredState = name, "http", "exact", "active"
		in.Hostname, in.PathPrefix = sql.NullString{String: custom, Valid: true}, sql.NullString{String: "/" + name, Valid: true}
		in.Origin = tunnelv1.RouteOriginRequest{Scheme: "http", Address: "127.0.0.1:3001"}
		in.Priority, in.ConnectTimeoutMS, in.IdleTimeoutMS, in.MaxConcurrentStreams = 100, 10000, 90000, 128
		if _, err := repo.CreateResourceRoute(f.ctx, in); err != nil {
			t.Fatal(err)
		}
		return in.RouteID
	}
	patch := func(route string, change func(*tunnelv1.RouteRecord)) {
		t.Helper()
		in := record(route)
		change(&in)
		if _, err := repo.PatchResourceRoute(f.ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	state := func(desired string) func(*tunnelv1.RouteRecord) {
		return func(in *tunnelv1.RouteRecord) { in.DesiredState, in.DesiredStateSet = desired, true }
	}
	remove := func(route string) {
		t.Helper()
		if _, err := repo.DeleteResourceRoute(f.ctx, record(route)); err != nil {
			t.Fatal(err)
		}
	}
	// expect: the routes the edge serves at the hostname, and the one its certificate is found through.
	expect := func(what, holder string, serving ...string) {
		t.Helper()
		f.exec(t, `UPDATE endpoint_edge_assignments SET observed_ready=true WHERE endpoint_id=$1 AND desired='active'`, tunnel)
		found, err := f.database.Queries().GetExactTunnelCertificateDomainForEdgeV1(f.ctx, dbsqlc.GetExactTunnelCertificateDomainForEdgeV1Params{Hostname: custom, EdgeNodeID: f.node, EdgeProcessEpoch: f.edge.ProcessEpoch})
		if err != nil || found.RouteID != holder {
			t.Errorf("%s: the edge finds the certificate through route %q (%v), want %q", what, found.RouteID, err, holder)
		}
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		at := map[string]bool{}
		for _, decision := range decisions {
			if decision.Binding.Hostname == custom {
				at[decision.Binding.RouteID] = true
			}
		}
		for _, route := range serving {
			if !at[route] {
				t.Errorf("%s: %s is not served at the hostname", what, route)
			}
			delete(at, route)
		}
		if len(at) != 0 {
			t.Errorf("%s: also served at the hostname: %v", what, at)
		}
	}

	second := add("second")
	expect("two paths", first, first, second)
	patch(first, state("disabled"))
	expect("the first one disabled", second, second)
	patch(first, state("active"))
	expect("the first one back", first, first, second)
	remove(first)
	expect("the first one deleted", second, second)
	third := add("third")
	patch(second, func(in *tunnelv1.RouteRecord) {
		in.MatchType, in.MatchTypeSet, in.HostnameSet = "exact", true, true
		in.Hostname = sql.NullString{String: "moved." + custom, Valid: true}
	})
	expect("the second one moved to another name", third, third)
	patch(third, state("disabled"))
	patch(third, state("active"))
	expect("the last one off and on", third, third)

	// A hostname bound to a disabled route goes at once to the active route that answers there, and back later.
	patch(third, state("disabled"))
	key := "share_domain_" + f.prefix
	bound, err := repo.CreateResourceDomain(f.ctx, tunnelv1.DomainRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, AccountID: f.account, TunnelID: tunnel, DomainID: "dom_" + key, RouteID: third,
		Hostname: "moved." + custom, MatchType: "exact", ChallengeReference: "dns-challenge://share", DNSTarget: "target.example.test", IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)),
		ActorID: f.account, AuditActorID: f.account, ActorType: "user", RequestID: "req_" + key, CorrelationID: "corr_" + key, Now: time.Now().UTC()})
	if err != nil || bound.Domain.RouteID != second || bound.Domain.HomeRouteID.String != third {
		t.Errorf("a hostname bound to a disabled route is at %q, home %q (%v), want at %q, home %q", bound.Domain.RouteID, bound.Domain.HomeRouteID.String, err, second, third)
	}
	patch(third, state("active"))
	var at string
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT route_id FROM tunnel_domains WHERE id=$1`, "dom_"+key).Scan(&at); err != nil || at != third {
		t.Errorf("after its route is enabled the hostname is at %q (%v), want %q", at, err, third)
	}
	remove(third)
	expect("a new route at a hostname whose route is gone", add("fourth"), "route_fourth_"+f.prefix)

	// Removing a route with its hostname is one step: a name another route still has stays, a refused removal changes nothing.
	fourth, fifth := "route_fourth_"+f.prefix, add("fifth")
	patch(fifth, state("disabled"))
	removeAll := func(route string, generation int64) error {
		in := record(route)
		in.RemoveDomain, in.ExpectedGeneration = true, in.ExpectedGeneration+generation
		_, err := repo.DeleteResourceRoute(f.ctx, in)
		return err
	}
	onTunnel := func(what string, want bool) {
		t.Helper()
		var live bool
		if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT deleted_at IS NULL FROM tunnel_domains WHERE id=$1`, "domain_"+f.prefix).Scan(&live); err != nil || live != want {
			t.Errorf("%s: the hostname is on the tunnel = %v (%v), want %v", what, live, err, want)
		}
	}
	if err := removeAll(fourth, 0); err != nil {
		t.Fatal(err)
	}
	onTunnel("removed while another path has the name", true)
	patch(fifth, state("active"))
	expect("the path that is left", fifth, fifth)
	if err := removeAll(fifth, 1); !errors.Is(err, tunnelv1.ErrGenerationConflict) {
		t.Errorf("a removal of an older state = %v", err)
	}
	onTunnel("a refused removal", true)
	// With the last path off, the hostname stays bound to the one removed before it.
	sixth := add("sixth")
	patch(sixth, state("disabled"))
	if err := removeAll(fifth, 0); err != nil {
		t.Fatal(err)
	}
	onTunnel("removed while a path that is off has the name", true)
	if err := removeAll(sixth, 0); err != nil {
		t.Fatal(err)
	}
	onTunnel("the last path removed", false)
	var recorded int
	if err := f.database.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM audit_events WHERE event_type='tunnel.domain_deleted' AND resource_id=$1`, tunnel).Scan(&recorded); err != nil || recorded != 1 {
		t.Errorf("hostname removals in the activity = %d (%v), want 1", recorded, err)
	}
}
