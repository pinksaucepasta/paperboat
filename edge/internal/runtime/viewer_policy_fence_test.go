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
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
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

// failingAdmissions refuses the next failures replacements.
type failingAdmissions struct {
	*datacarrier.DurableAdmissionRegistry
	failures int
}

func (f *failingAdmissions) Replace(admissions []datacarrier.DurableAdmission, now time.Time) error {
	if f.failures > 0 {
		f.failures--
		return errors.New("admissions are not taken")
	}
	return f.DurableAdmissionRegistry.Replace(admissions, now)
}

// An access change that failed half way, then another one: the retry has other rules than the first try staged. It must
// go through, or the old access would serve until the edge restarts.
func TestRouteWorkerAppliesTheNextAccessChangeAfterAFailedOne(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	web := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "web")
	registry := route.NewRegistry()
	durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	admissions := &failingAdmissions{DurableAdmissionRegistry: durable}
	source := &workerSnapshotSource{}
	worker := &RouteWorker{
		Registry: registry, Source: source, Observer: &appendRouteObserver{}, State: node.New("edge_1"), NodeID: "edge_1", ProcessEpoch: "edge_epoch_1",
		Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions, Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	change := func(mode string, generation uint64) error {
		web.AccessMode, web.ViewerPolicyGeneration = mode, generation
		source.snapshot = control.RouteSnapshot{Routes: []control.RouteAssignment{web}, Complete: true, Canonical: true}
		return worker.reconcile(t.Context())
	}
	if err := change("public", 1); err != nil {
		t.Fatal(err)
	}
	lease, _, err := registry.Acquire(t.Context(), web.PublicHost, "/")
	if err != nil {
		t.Fatal(err)
	}
	admissions.failures = 1
	if err := change("team", 2); err == nil {
		t.Fatal("the first change did not fail")
	}
	if err := change("private", 3); err != nil {
		t.Fatalf("the change after a failed one: %v", err)
	}
	if match, err := registry.Match(web.PublicHost, "/"); err != nil || match.Rule.AccessMode != "private" || match.Rule.ViewerPolicyGeneration != 3 {
		t.Fatalf("served: %+v, %v", match.Rule, err)
	}
	if lease.Context().Err() == nil {
		t.Fatal("a stream admitted under the old access goes on")
	}
}

func TestOnlyAccessChanged(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	served := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "web")
	served.RewriteRules = &tunnelrouterules.Rules{}
	for name, test := range map[string]struct {
		change func(*control.RouteAssignment)
		want   bool
	}{
		"access alone": {func(*control.RouteAssignment) {}, true},
		"observation": {func(a *control.RouteAssignment) {
			a.State, a.ObservedState, a.RouteState, a.RouteReason = "staged", "pending", "pending", "waiting"
		}, true},
		"equal rules, read again": {func(a *control.RouteAssignment) { a.RewriteRules = &tunnelrouterules.Rules{} }, true},
		"rules": {func(a *control.RouteAssignment) {
			a.RewriteRules = &tunnelrouterules.Rules{RequestHeaders: []tunnelrouterules.HeaderRule{{Op: tunnelrouterules.OpRemove, Name: "X-Role"}}}
		}, false},
		"entry":         {func(a *control.RouteAssignment) { a.Entry = "other" }, false},
		"resource":      {func(a *control.RouteAssignment) { a.ResourceID = "other" }, false},
		"listener":      {func(a *control.RouteAssignment) { a.PublicTCPListenerID = "other" }, false},
		"port":          {func(a *control.RouteAssignment) { a.PublicTCPPort = 20000 }, false},
		"desired state": {func(a *control.RouteAssignment) { a.DesiredState = "deleted" }, false},
		"environment":   {func(a *control.RouteAssignment) { a.Environment = "other" }, false},
		"carrier":       {func(a *control.RouteAssignment) { a.ConnectorSessionID = "other" }, false},
		"revision":      {func(a *control.RouteAssignment) { a.Revision++ }, false},
	} {
		next := served
		next.AccessMode, next.ViewerPolicyGeneration = "team", 2
		test.change(&next)
		if got := onlyAccessChanged(served, next); got != test.want {
			t.Errorf("%s: %v, want %v", name, got, test.want)
		}
	}
}
