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

func TestRouteWorkerRetainsLKGAdmissionUntilReplacementPromotion(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	old := durableWorkerAssignment(publicKey, thumbprint, "route_lkg", "assignment_lkg_old", route.TunnelHTTPSWSS)
	newAssignment := old
	newAssignment.AssignmentID = "assignment_lkg_new"
	newAssignment.AssignmentGeneration = 2
	newAssignment.Revision = 2
	newAssignment.Generation = 2
	newAssignment.ConnectorSessionID = "session_lkg_new"
	newAssignment.ConnectorProcessGeneration = 2
	newAssignment.ConfigGeneration = 2
	newAssignment.ConfigContentHash = "sha256:abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd"
	newAssignment.State = "staged"

	canonical := route.NewRegistry("")
	durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	state := node.New("edge_1")
	state.MarkReady()
	source := &workerSnapshotSource{snapshot: control.RouteSnapshot{
		Routes: []control.RouteAssignment{old}, Complete: true, Canonical: true,
	}}
	var readyErr error
	worker := &RouteWorker{
		Registry: canonical, Source: source, Observer: &appendRouteObserver{}, State: state,
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{},
		DurableAdmissions: durable, Ready: func(context.Context, []route.RouteRule) error { return readyErr },
		Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = worker.Shutdown(ctx)
	}()

	source.snapshot.Routes = []control.RouteAssignment{old, newAssignment}
	readyErr = errors.New("replacement origin unavailable")
	if err := worker.reconcile(context.Background()); !errors.Is(err, readyErr) {
		t.Fatalf("failed replacement error = %v, want %v", err, readyErr)
	}
	admissions := durable.Snapshot()
	if len(admissions) != 2 {
		t.Fatalf("admissions during failed replacement = %+v, want LKG and staged candidate", admissions)
	}
	seen := make(map[string]bool, len(admissions))
	for _, admission := range admissions {
		seen[admission.AssignmentID] = true
	}
	if !seen[old.AssignmentID] || !seen[newAssignment.AssignmentID] {
		t.Fatalf("admissions during failed replacement = %+v, want both assignments", admissions)
	}
	if _, err := canonical.Match(old.PublicHost, "/still-live"); err != nil {
		t.Fatalf("LKG route disappeared during failed replacement: %v", err)
	}

	// A second authenticated process replaces the failed pending candidate.
	previousCandidateID := newAssignment.AssignmentID
	newAssignment.AssignmentID = "assignment_lkg_newer"
	newAssignment.AssignmentGeneration = 3
	newAssignment.ConnectorSessionID = "session_lkg_newer"
	newAssignment.ConnectorProcessGeneration = 3
	source.snapshot.Routes = []control.RouteAssignment{old, newAssignment}
	if err := worker.reconcile(context.Background()); !errors.Is(err, readyErr) {
		t.Fatalf("new pending replacement error=%v", err)
	}
	admissions = durable.Snapshot()
	seen = make(map[string]bool, len(admissions))
	for _, admission := range admissions {
		seen[admission.AssignmentID] = true
	}
	if len(admissions) != 2 || !seen[old.AssignmentID] || !seen[newAssignment.AssignmentID] || seen[previousCandidateID] {
		t.Fatalf("changed pending process did not replace exact admissions: %v", seen)
	}
	readyErr = nil
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	admissions = durable.Snapshot()
	if len(admissions) != 1 || admissions[0].AssignmentID != newAssignment.AssignmentID {
		t.Fatalf("admissions after promotion = %+v, want only replacement", admissions)
	}
	match, err := canonical.Match(newAssignment.PublicHost, "/promoted")
	if err != nil {
		t.Fatal(err)
	}
	if match.Rule.AssignmentID != newAssignment.AssignmentID {
		t.Fatalf("active route assignment = %s, want %s", match.Rule.AssignmentID, newAssignment.AssignmentID)
	}
}

// pb update, 2026-12-24: a tunnel's assignment keeps its id when the machine's next worker takes it over, so the old
// worker's admission was dropped as a duplicate and every new request got 503 until the new one served (2.5 to 3.9 s).
func TestRouteWorkerKeepsTheOldWorkersAdmissionUntilTheNextServes(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	old := durableWorkerAssignment(publicKey, thumbprint, "route_update", "epa_route_update", route.TunnelHTTPSWSS)
	next := old
	next.AssignmentGeneration = old.AssignmentGeneration + 1
	next.ConnectorSessionID = "session_next_worker"
	next.ConnectorProcessGeneration = old.ConnectorProcessGeneration + 1
	durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	state := node.New("edge_1")
	state.MarkReady()
	source := &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{old}, Complete: true, Canonical: true}}
	var readyErr error
	worker := &RouteWorker{
		Registry: route.NewRegistry(""), Source: source, Observer: &appendRouteObserver{}, State: state,
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{},
		DurableAdmissions: durable, Ready: func(context.Context, []route.RouteRule) error { return readyErr },
		Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	if err := worker.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = worker.Shutdown(ctx)
	}()
	sessions := func() map[string]bool {
		held := map[string]bool{}
		for _, admission := range durable.Snapshot() {
			held[admission.Identity.SessionID] = true
		}
		return held
	}

	source.snapshot.Routes = []control.RouteAssignment{next}
	readyErr = errors.New("the next worker does not serve the route yet")
	var end time.Time
	for range 2 { // the retry replays the older generation, which the admission fence allows for a held row only
		if err := worker.reconcile(context.Background()); !errors.Is(err, readyErr) {
			t.Fatalf("reconcile = %v, want %v", err, readyErr)
		}
		if held := sessions(); len(held) != 2 || !held[old.ConnectorSessionID] || !held[next.ConnectorSessionID] {
			t.Fatalf("admitted sessions while the next worker starts = %v, want the old and the next", held)
		}
		for _, admission := range durable.Snapshot() {
			switch until := admission.ServesUntil; {
			case admission.Identity.SessionID == next.ConnectorSessionID:
				if !until.IsZero() {
					t.Fatal("the next worker's admission ends")
				}
			case until.IsZero() || time.Until(until) > replacedWorkerGrace || !end.IsZero() && !until.Equal(end):
				t.Fatalf("the replaced worker is admitted until %v (first %v), want one fixed end", until, end)
			default:
				end = until
			}
		}
		worker.canonicalPendingAdmissions = false // the next retry installs the set again
	}
	readyErr = nil
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if held := sessions(); len(held) != 1 || !held[next.ConnectorSessionID] {
		t.Fatalf("admitted sessions once the next worker serves = %v, want only its own", held)
	}
}

// The old worker's admission is kept for the same machine only: another machine, another key or a changed audience ends it.
func TestReplacedWorkerIsTheSameMachineWithTheSameAccess(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	old := durableWorkerAssignment(publicKey, thumbprint, "route_update", "epa_route_update", route.TunnelHTTPSWSS)
	next := old
	next.ConnectorSessionID = "session_next_worker"
	next.AssignmentGeneration++
	if !replacedWorker(old, next) {
		t.Fatal("the next worker of the same machine is not recognized")
	}
	for name, change := range map[string]func(*control.RouteAssignment){
		"machine":  func(a *control.RouteAssignment) { a.HostID = "machine_other" },
		"key":      func(a *control.RouteAssignment) { a.MachineIdentityPublicKey = "other" },
		"account":  func(a *control.RouteAssignment) { a.AccountID = "account_other" },
		"audience": func(a *control.RouteAssignment) { a.AccessMode = "other" },
		"policy":   func(a *control.RouteAssignment) { a.ViewerPolicyGeneration++ },
		"session":  func(a *control.RouteAssignment) { a.ConnectorSessionID = old.ConnectorSessionID },
		"route":    func(a *control.RouteAssignment) { a.RouteID = "route_other" },
		"older":    func(a *control.RouteAssignment) { a.AssignmentGeneration = old.AssignmentGeneration },
	} {
		changed := next
		change(&changed)
		if replacedWorker(old, changed) {
			t.Errorf("another %s keeps the old admission", name)
		}
	}
}
