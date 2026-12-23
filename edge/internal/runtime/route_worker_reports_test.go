package runtime

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

// A tunnel the server already has as ready is not reported again, and above all not as prepared (the server takes that as not
// ready) because another tunnel changed. A lost or refused report and the net every fullReportEvery still reach the server.
func TestRouteWorkerReportsOnlyWhatTheServerDoesNotHave(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	durable, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	state := node.New("edge_1")
	state.MarkReady()
	source, observer := &workerSnapshotSource{}, &trk35RouteObserver{failure: errors.New("lost report")}
	worker := &RouteWorker{
		Registry: route.NewRegistry("", ""), Source: source, Observer: observer, State: state,
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{},
		DurableAdmissions: durable, Ready: func(context.Context, []route.RouteRule) error { return nil },
	}
	serve := func(states map[string]string) {
		routes := []control.RouteAssignment{}
		for _, name := range []string{"a", "b", "c"} {
			if state, ok := states[name]; ok {
				assignment := durableWorkerAssignmentForTunnel(publicKey, thumbprint, name)
				assignment.ObservedState = state
				routes = append(routes, assignment)
			}
		}
		source.snapshot = control.RouteSnapshot{Routes: routes, Complete: true, Canonical: true}
	}
	expect := func(why string, fails bool, want ...string) {
		t.Helper()
		observer.observed = nil
		if err := worker.reconcile(t.Context()); (err != nil) != fails {
			t.Fatalf("%s: %v", why, err)
		}
		got := []string{}
		for _, o := range observer.observed {
			got = append(got, o.ObservedState+" "+o.AssignmentID)
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Fatalf("%s: reported %v, want %v", why, got, want)
		}
	}
	serve(map[string]string{"a": "pending", "b": "pending"})
	expect("two new tunnels", false, "prepared assignment_a", "prepared assignment_b", "ready assignment_a", "ready assignment_b")
	serve(map[string]string{"a": "ready", "b": "ready"})
	expect("nothing new", false)
	serve(map[string]string{"a": "ready", "b": "pending"})
	expect("the server lost one", false, "ready assignment_b")
	serve(map[string]string{"a": "ready", "b": "ready", "c": "pending"})
	expect("a third tunnel", false, "prepared assignment_c", "ready assignment_c")
	serve(map[string]string{"a": "ready", "b": "ready", "c": "ready"})
	worker.canonicalPublicationPending = true
	observer.failures = 1
	expect("a report is lost", true)
	expect("after a lost report", false, "ready assignment_a", "ready assignment_b", "ready assignment_c")
	expect("nothing new again", false)
	source.err = errors.Join(control.ErrControlUnavailable, control.ErrRouteSnapshotMoved)
	expect("tunnels are created while the edge reads its pages", true)
	source.err = nil
	expect("the pages are read again", false)
	source.err = errors.New("the server restarts")
	expect("the server is away", true)
	source.err = nil
	expect("the server is back", false, "ready assignment_a", "ready assignment_b", "ready assignment_c")
	worker.canonicalReportedAt = time.Now().Add(-fullReportEvery)
	expect("the net", false, "ready assignment_a", "ready assignment_b", "ready assignment_c")
}
