package ingressprojection

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	wire "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"

	"github.com/pinksaucepasta/paperboat/server/internal/accountingauthority"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

// One route whose decision cannot be issued must not fail an edge's whole ingress snapshot (prod
// 2026-10-23: ~1 in 3 desired-state pulls answered 503 control_unavailable, so every route on the
// edge kept retrying). In an edge snapshot that route is withheld; elsewhere the projection fails.
func TestIngressRowFailureWithholdsOneRouteOnlyInAnEdgeSnapshot(t *testing.T) {
	ctx := context.Background()
	edge, daemon := SQLIngressSource{edge: true}, SQLIngressSource{}
	for _, err := range []error{wire.ErrIngressDenied, wire.ErrInvalidInput, accountingauthority.ErrUnavailable, errors.Join(accountingauthority.ErrUnavailable), sql.ErrNoRows} {
		if got := edge.rowFailed(ctx, "accounting", "route_01", "name.example.test", err); got != nil {
			t.Fatalf("edge snapshot failed on a per-route %v: %v", err, got)
		}
		if got := daemon.rowFailed(ctx, "accounting", "route_01", "name.example.test", err); !errors.Is(got, err) {
			t.Fatalf("daemon projection swallowed %v", err)
		}
	}
	outage := errors.New("database unavailable")
	if got := edge.rowFailed(ctx, "accounting", "route_01", "name.example.test", outage); got != outage {
		t.Fatalf("edge snapshot withheld a route on an outage: %v", got)
	}
}

// A route withheld for an internal failure (accounting, a missing payer row) is one tracker report per streak while
// every pull withholds it again, and its next admission ends the streak; a route's own denial is never reported.
func TestWithheldRouteReportsOncePerStreak(t *testing.T) {
	ctx := context.Background()
	edge := SQLIngressSource{edge: true}
	streaksBefore := func(route string) uint64 { return supportreport.EndStreak(ctx, &withheldRoutes, route, "http_edge") }
	for i := 0; i < 1000; i++ {
		edge.rowFailed(ctx, "accounting", "route_streak", "name.example.test", accountingauthority.ErrUnavailable)
		edge.rowFailed(ctx, "projection", "route_denied", "name.example.test", wire.ErrIngressDenied)
	}
	if got := streaksBefore("route_denied"); got != 0 {
		t.Fatalf("a denied route started a failure streak (%d)", got)
	}
	if !supportreport.CaptureStreak(ctx, &withheldRoutes, "route_other", "http_edge", "edge_route_assignment", "edge_admission_unavailable", sql.ErrNoRows) {
		t.Fatal("another route's failure was held back")
	}
	if supportreport.CaptureStreak(ctx, &withheldRoutes, "route_streak", "http_edge", "edge_route_assignment", "edge_admission_unavailable", accountingauthority.ErrUnavailable) {
		t.Fatal("the 1001st withhold of one route was reported again")
	}
	admittedRoute(ctx, "route_streak")
	if streaksBefore("route_streak") != 0 {
		t.Fatal("admission did not end the route's streak")
	}
	streaksBefore("route_other")
}

// A route withheld for the server's own failure is named to the edge (unavailable: its visitors get 503, not 404); a
// route its own data denies is not.
func TestWithheldRouteForOurFailureIsNamedToTheEdge(t *testing.T) {
	ctx := context.Background()
	var unavailable []wire.IngressUnavailable
	edge := SQLIngressSource{edge: true, Unavailable: &unavailable}
	edge.rowFailed(ctx, "accounting", "route_acct", "acct.preview.test", accountingauthority.ErrUnavailable)
	edge.rowFailed(ctx, "entitlement", "route_payer", "payer.example.test", sql.ErrNoRows)
	edge.rowFailed(ctx, "projection", "route_own", "denied.example.test", wire.ErrIngressDenied)
	if len(unavailable) != 2 || unavailable[0].Hostname != "acct.preview.test" || unavailable[1].Hostname != "payer.example.test" {
		t.Fatalf("unavailable names %+v", unavailable)
	}
	admittedRoute(ctx, "route_acct")
	admittedRoute(ctx, "route_payer")
}
