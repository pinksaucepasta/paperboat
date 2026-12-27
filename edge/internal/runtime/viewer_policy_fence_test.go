package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

func TestRouteWorkerFencesChangedViewerPolicyWithoutDroppingOtherRoutes(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	public := durableWorkerAssignment(publicKey, thumbprint, "route_policy", "assignment_policy_public", route.TunnelHTTPSWSS)
	other := public
	other.RouteID, other.AssignmentID = "route_policy_other", "assignment_policy_other"
	other.PublicHost, other.MatchHostname = "other.example.test", "other.example.test"
	restricted := public
	restricted.AssignmentID = "assignment_policy_restricted"
	restricted.AssignmentGeneration = 2
	restricted.AccessMode = "team"
	restricted.ViewerPolicyGeneration = 2
	restricted.State = "staged"

	registry := route.NewRegistry()
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	state := node.New("edge_1")
	state.MarkReady()
	source := &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{public, other}, Complete: true, Canonical: true}}
	observer := &appendRouteObserver{}
	carrierError := errors.New("restricted route carrier is not ready")
	var readinessErr error
	worker := &RouteWorker{
		Registry: registry, Source: source, Observer: observer, State: state, NodeID: "edge_1", ProcessEpoch: "edge_epoch_1",
		Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions,
		Ready: func(context.Context, []route.RouteRule) error { return readinessErr },
		Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = worker.Shutdown(ctx)
	}()
	publicLease, _, err := registry.Acquire(context.Background(), public.PublicHost, "/active")
	if err != nil {
		t.Fatal(err)
	}
	otherLease, _, err := registry.Acquire(context.Background(), other.PublicHost, "/active")
	if err != nil {
		t.Fatal(err)
	}

	source.snapshot.Routes = []control.RouteAssignment{public, other, restricted}
	readinessErr = carrierError
	if err := worker.reconcile(context.Background()); !errors.Is(err, carrierError) {
		t.Fatalf("restricted readiness error = %v, want %v", err, carrierError)
	}
	select {
	case <-publicLease.Context().Done():
	default:
		t.Fatal("old public route stream was not canceled")
	}
	select {
	case <-otherLease.Context().Done():
		t.Fatal("unrelated route stream was canceled by the policy fence")
	default:
	}
	if _, err := registry.Match(public.PublicHost, "/new"); !errors.Is(err, route.ErrNoMatch) {
		t.Fatalf("old public route still admits requests: %v", err)
	}
	if match, err := registry.Match(other.PublicHost, "/new"); err != nil || match.Rule.RouteID != other.RouteID {
		t.Fatalf("unaffected route unavailable after fence: %+v, %v", match, err)
	}
	seenDetached := false
	for _, observation := range observer.observations {
		if observation.AssignmentID == public.AssignmentID && observation.ObservedState == "detached" {
			seenDetached = observation.AccessMode == "public" && uint64(observation.ViewerPolicyGeneration) == public.ViewerPolicyGeneration
		}
	}
	if !seenDetached {
		t.Fatalf("old assignment did not receive an exact detached observation: %+v", observer.observations)
	}
	for _, admission := range admissions.Snapshot() {
		if admission.AssignmentID == public.AssignmentID {
			t.Fatalf("old public assignment remained authorized after fence: %+v", admission)
		}
	}

	_ = otherLease.Close()
	readinessErr = nil
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	match, err := registry.Match(restricted.PublicHost, "/restricted")
	if err != nil || match.Rule.AccessMode != "team" || match.Rule.ViewerPolicyGeneration != 2 {
		t.Fatalf("restricted route projection = %+v, %v", match.Rule, err)
	}
	seenReady := false
	for _, observation := range observer.observations {
		if observation.AssignmentID == restricted.AssignmentID && observation.ObservedState == "ready" {
			seenReady = observation.AccessMode == "team" && uint64(observation.ViewerPolicyGeneration) == restricted.ViewerPolicyGeneration
		}
	}
	if !seenReady {
		t.Fatalf("restricted assignment did not receive exact ready observation: %+v", observer.observations)
	}
	_ = publicLease.Close()
}

// Another access rule on a route already served here takes effect in one step: the old streams end, the new rule serves, and
// the server never hears that the route is not ready. A route that also moved to another carrier is still reported so.
func TestRouteWorkerServesOnWhenOnlyTheAccessChanged(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	web := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "web")
	tcp := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "tcp")
	tcp.Kind, tcp.Protocol, tcp.OriginScheme, tcp.PathPrefix, tcp.MatchType = string(route.TunnelTCP), "tcp", "tcp", "", route.MatchManagedExact
	tcp.PublicHost = "11111111-1111-4111-8111-111111111111.tunnels.example.test"
	tcp.MatchHostname = tcp.PublicHost
	web.ObservedState, tcp.ObservedState = "ready", "ready"

	registry := route.NewRegistry()
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{web, tcp}, Complete: true, Canonical: true}}
	observer, carrier := &appendRouteObserver{}, &workerCarrierProbe{}
	invalidations := 0
	var staleRule bool
	worker := &RouteWorker{
		Registry: registry, Source: source, Observer: observer, State: node.New("edge_1"), NodeID: "edge_1", ProcessEpoch: "edge_epoch_1",
		Carrier: carrier, PublicTCP: carrier, DurableAdmissions: admissions, Pulse: make(chan time.Time), DrainTimeout: time.Second,
		InvalidateIngressAuthority: func() {
			invalidations++
			if match, err := registry.Match(web.PublicHost, "/"); err == nil && match.Rule.ViewerPolicyGeneration == 2 {
				staleRule = invalidations == 2
			}
		},
	}
	if err := worker.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	lease, _, err := registry.Acquire(t.Context(), web.PublicHost, "/")
	if err != nil {
		t.Fatal(err)
	}
	notReady := func() (ids []string) {
		for _, o := range observer.observations {
			if o.ObservedState != "ready" {
				ids = append(ids, o.ObservedState+" "+o.AssignmentID)
			}
		}
		return ids
	}

	observer.observations, invalidations = nil, 1
	web.AccessMode, web.ViewerPolicyGeneration, tcp.ViewerPolicyGeneration = "team", 2, 2
	source.snapshot.Routes = []control.RouteAssignment{web, tcp}
	if err := worker.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := notReady(); len(got) != 0 {
		t.Fatalf("a served route whose access changed was reported %v", got)
	}
	if lease.Context().Err() == nil {
		t.Fatal("a stream admitted under the old access goes on")
	}
	if match, err := registry.Match(web.PublicHost, "/"); err != nil || match.Rule.AccessMode != "team" || match.Rule.ViewerPolicyGeneration != 2 {
		t.Fatalf("the new access is not served: %+v, %v", match.Rule, err)
	}
	if invalidations < 2 || staleRule {
		t.Fatal("the new rule was selectable before the old access decisions were dropped")
	}

	// The next change comes with another carrier that is not there: the route is not served, and the server is told.
	observer.observations = nil
	web.ViewerPolicyGeneration, web.AssignmentGeneration, web.ConnectorSessionID = 3, 2, "session_web_next"
	source.snapshot.Routes = []control.RouteAssignment{web, tcp}
	carrier.probeErrors = map[string]error{web.TunnelID: errors.New("the carrier is not there")}
	_ = worker.reconcile(t.Context())
	if got := notReady(); len(got) != 1 || got[0] != "detached "+web.AssignmentID {
		t.Fatalf("a route that is not ready was reported %v", got)
	}
	if _, err := registry.Match(web.PublicHost, "/"); !errors.Is(err, route.ErrNoMatch) {
		t.Fatalf("a route without its carrier is served: %v", err)
	}
}
