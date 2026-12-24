package runtime

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/node"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

// One bad route, or a conflict, costs only the routes concerned, on a fresh start and on an update: another account's
// routes are served and take their changes, the edge stays ready, and it is reported once with the route ids.
func TestOneBadRouteOrConflictCostsOnlyTheRoutesConcerned(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	of := func(suffix string, change func(*control.RouteAssignment)) control.RouteAssignment {
		a := durableWorkerAssignmentForTunnel(publicKey, thumbprint, suffix)
		a.AccountID = "account_" + suffix
		if change != nil {
			change(&a)
		}
		return a
	}
	path := func(prefix string) []control.RouteAssignment {
		return []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) { a.PathPrefix = prefix })}
	}
	second := func(change func(*control.RouteAssignment)) []control.RouteAssignment {
		return []control.RouteAssignment{of("bad", nil), of("bad", func(a *control.RouteAssignment) {
			a.RouteID, a.AssignmentID = "route_bad2", "assignment_bad2"
			change(a)
		})}
	}
	otherPath := func(a *control.RouteAssignment) {
		a.RouteID, a.AssignmentID, a.PathPrefix = "route_bad3", "assignment_bad3", "/only-mine"
	}
	for _, c := range []struct {
		name  string
		event string // what the log calls it
		rows  []control.RouteAssignment
		want  error // the answer on the bad route's address
	}{
		{"a path with //", "routes_left_out", path("//"), route.ErrNoMatch},
		{"a path with ..", "routes_left_out", path("/a/../b"), route.ErrNoMatch},
		{"a path with ?", "routes_left_out", path("/a?b"), route.ErrNoMatch},
		{"a path with #", "routes_left_out", path("/a#b"), route.ErrNoMatch},
		{"a name that is none", "routes_left_out", []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) { a.MatchHostname = "-.example.test" })}, route.ErrNoMatch},
		{"a domain that is none", "routes_left_out", []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) {
			a.DomainBindings = []control.DomainBinding{{ID: "domain_bad", Generation: 1, Hostname: "a_b.example.test", MatchType: route.MatchExact}}
		})}, route.ErrMatchConflict},
		{"two domains with one id", "routes_left_out", []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) {
			a.DomainBindings = []control.DomainBinding{
				{ID: "domain_bad", Generation: 1, Hostname: "one.example.test", MatchType: route.MatchExact},
				{ID: "domain_bad", Generation: 1, Hostname: "two.example.test", MatchType: route.MatchExact},
				{ID: "domain_bad", Generation: 1, Hostname: "two.example.test", MatchType: route.MatchExact},
			}
		})}, route.ErrMatchConflict},
		{"an unknown state", "routes_left_out", []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) { a.State = "paused" })}, route.ErrMatchConflict},
		{"a withdrawn row without its machine", "routes_left_out", []control.RouteAssignment{of("bad", func(a *control.RouteAssignment) { a.State, a.HostID = "draining", "" })}, route.ErrNoMatch},
		{"two active rows of one route", "routes_left_out", []control.RouteAssignment{of("bad", nil), of("bad", func(a *control.RouteAssignment) { a.AssignmentID = "assignment_bad2" })}, route.ErrMatchConflict},
		{"one route with two audiences", "routes_left_out", []control.RouteAssignment{of("bad", nil), of("bad", func(a *control.RouteAssignment) {
			a.AssignmentID, a.ConnectorID, a.AccessMode = "assignment_bad2", "connector_bad2", "private"
		})}, route.ErrMatchConflict},
		{"two routes of a tunnel at one place", "routes_in_conflict", second(func(*control.RouteAssignment) {}), route.ErrMatchConflict},
		{"routes of two accounts at one place", "routes_in_conflict", second(func(a *control.RouteAssignment) {
			a.AccountID, a.HostID, a.TunnelID, a.ConnectorID, a.ConnectorSessionID = "account_x", "host_x", "tunnel_x", "connector_x", "session_x"
		}), route.ErrMatchConflict},
		{"a conflict, and another path of the address", "routes_in_conflict", append(second(func(*control.RouteAssignment) {}), of("bad", otherPath)), route.ErrMatchConflict},
	} {
		for _, start := range []string{"fresh start", "update"} {
			t.Run(c.name+"/"+start, func(t *testing.T) {
				var log bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
				t.Cleanup(func() { slog.SetDefault(previous) })
				var faults []reporting.Fault
				reporter, sent, err := reporting.NewRecordingReporter("paperboat-edge", func(f reporting.Fault) { faults = append(faults, f) })
				if err != nil {
					t.Fatal(err)
				}
				registry := route.NewRegistry("")
				admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
				if err != nil {
					t.Fatal(err)
				}
				state := node.New("edge_1")
				state.MarkReady()
				source := &workerSnapshotSource{}
				observer := &appendRouteObserver{}
				worker := &RouteWorker{
					Registry: registry, Source: source, Observer: observer, State: state, Reporter: reporter,
					NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions,
					Ready: func(context.Context, []route.RouteRule) error { return nil }, Pulse: make(chan time.Time), DrainTimeout: time.Second,
				}
				set := func(rows ...control.RouteAssignment) {
					source.snapshot = control.RouteSnapshot{Routes: rows, Complete: true, Canonical: true}
				}
				healthy, later := of("healthy", nil), of("later", nil)
				if start == "update" {
					set(healthy)
				} else {
					set(append([]control.RouteAssignment{healthy}, c.rows...)...)
				}
				if err := worker.Start(context.Background()); err != nil {
					t.Fatalf("the edge does not start: %v", err)
				}
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
					defer cancel()
					_ = worker.Shutdown(ctx)
				})
				pass := func(rows ...control.RouteAssignment) {
					t.Helper()
					set(rows...)
					err := worker.reconcile(context.Background())
					worker.recordReconcile(context.Background(), err)
					if err != nil || !state.Snapshot().Ready {
						t.Fatalf("the edge is ready: %t, %v", state.Snapshot().Ready, err)
					}
				}
				pass(append([]control.RouteAssignment{healthy}, c.rows...)...)
				pass(append([]control.RouteAssignment{healthy, later}, c.rows...)...)
				for _, a := range []control.RouteAssignment{healthy, later} {
					if match, err := registry.Match(a.PublicHost, "/x"); err != nil || match.Rule.RouteID != a.RouteID {
						t.Errorf("%s of another account: %q, %v", a.RouteID, match.Rule.RouteID, err)
					}
				}
				bad := of("bad", nil).PublicHost
				if match, err := registry.Match(bad, "/x"); !errors.Is(err, c.want) {
					t.Errorf("the bad address: route %q, %v; want %v", match.Rule.RouteID, err, c.want)
				}
				if c.rows[len(c.rows)-1].RouteID == "route_bad3" {
					if match, err := registry.Match(bad, "/only-mine/x"); err != nil || match.Rule.RouteID != "route_bad3" {
						t.Errorf("another path of the address in conflict: %q, %v", match.Rule.RouteID, err)
					}
				}
				for _, domain := range c.rows[0].DomainBindings {
					if _, err := registry.Match(domain.Hostname, "/x"); domain.Hostname != "a_b.example.test" && !errors.Is(err, c.want) {
						t.Errorf("its domain %s: %v; want %v", domain.Hostname, err, c.want)
					}
				}
				for _, o := range observer.observations {
					if c.event == "routes_left_out" && o.RouteID == "route_bad" {
						t.Errorf("a route left out was reported to the server as %s", o.ObservedState)
					}
				}
				line := ""
				for _, l := range strings.Split(log.String(), "\n") {
					if strings.Contains(l, "msg="+c.event) {
						if line != "" {
							t.Errorf("reported again: %s", l)
						}
						line = l
					}
				}
				if !strings.Contains(line, "route_bad") || strings.Contains(line, "example.test") {
					t.Errorf("log line %q; want the route ids and no hostname", line)
				}
				if len(faults) != 1 || len(sent()) != 1 || faults[0].Code != "route_refused" || !strings.Contains(line, faults[0].SupportReference) {
					t.Errorf("sent to the error tracker: %d of %+v, want one route_refused with the log line's reference", len(sent()), faults)
				}
				pass(healthy, later) // the row is repaired or gone
				if registry.Generation() == 0 || !strings.Contains(log.String(), c.event+" count=0") {
					t.Errorf("the end of it is not logged: %s", log.String())
				}
			})
		}
	}
}

// A route left out never opens its path through a shorter one: /admin had rules of its own, so it is refused, not answered by
// "/", on a fresh start, on an update, and while another route's audience changes.
func TestARouteLeftOutKeepsItsPathClosed(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	root := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "app")
	admin := root
	admin.RouteID, admin.AssignmentID, admin.PathPrefix, admin.Protocol = "route_admin", "assignment_admin", "/admin", "http"
	admin.RewriteRules = &tunnelrouterules.Rules{RequestHeaders: []tunnelrouterules.HeaderRule{{Op: tunnelrouterules.OpRemove, Name: "X-Role"}}}
	bad := admin
	bad.HostOverride = "not a host"
	nameless := bad
	nameless.RouteID, nameless.AssignmentID, nameless.PathPrefix = "route_nameless", "assignment_nameless", "/"
	nameless.PublicHost, nameless.MatchHostname, nameless.MatchType = "", "", route.MatchCatchAll
	other := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "other")
	members := other
	members.AccessMode, members.ViewerPolicyGeneration, members.AssignmentGeneration = "private", 2, 2

	registry := route.NewRegistry("")
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &workerSnapshotSource{}
	var probing error
	worker := &RouteWorker{
		Registry: registry, Source: source, Observer: &appendRouteObserver{}, State: node.New("edge_1"),
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions,
		Ready: func(context.Context, []route.RouteRule) error { return probing }, Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	for _, step := range []struct {
		name    string
		rows    []control.RouteAssignment
		probing error
		admin   error
	}{
		{"fresh start", []control.RouteAssignment{root, bad, nameless, other}, nil, route.ErrMatchConflict},
		{"repaired", []control.RouteAssignment{root, admin, other}, nil, nil},
		{"bad again", []control.RouteAssignment{root, bad, nameless, other}, nil, route.ErrMatchConflict},
		{"another route's audience changes and is not ready", []control.RouteAssignment{root, bad, nameless, members}, errors.New("not ready"), route.ErrMatchConflict},
		{"its audience has changed", []control.RouteAssignment{root, bad, nameless, members}, nil, route.ErrMatchConflict},
	} {
		source.snapshot = control.RouteSnapshot{Routes: step.rows, Complete: true, Canonical: true}
		probing = step.probing
		if err := worker.reconcile(context.Background()); err != nil && step.probing == nil {
			t.Errorf("%s: %v", step.name, err)
		}
		for path, id := range map[string]string{"/admin": "route_admin", "/admin/x": "route_admin", "/": "route_app", "/administration": "route_app"} {
			var want error
			if id == "route_admin" && step.admin != nil {
				id, want = "", step.admin
			}
			if match, err := registry.Match(root.PublicHost, path); !errors.Is(err, want) || match.Rule.RouteID != id {
				t.Errorf("%s: %s = %q, %v; want %q, %v", step.name, path, match.Rule.RouteID, err, id, want)
			}
		}
		if _, err := registry.Match("unknown.example.test", "/"); !errors.Is(err, route.ErrNoMatch) {
			t.Errorf("%s: a route without a name refuses every name: %v", step.name, err)
		}
	}
}

// The server did not take the report of a prepared generation, and until the retry a route's observed state changed: the
// retry stages the new rules. It once kept the number of the first try and got a conflict for as long as nothing else changed.
func TestARetryTakesAnObservedStateThatChanged(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	row := durableWorkerAssignmentForTunnel(publicKey, thumbprint, "app")
	row.ObservedState = "pending"
	registry := route.NewRegistry("")
	admissions, err := datacarrier.NewDurableAdmissionRegistry(datacarrier.DurableAdmissionRegistryConfig{NodeID: "edge_1", ProcessEpoch: "edge_epoch_1"})
	if err != nil {
		t.Fatal(err)
	}
	source := &workerSnapshotSource{snapshot: control.RouteSnapshot{Routes: []control.RouteAssignment{row}, Complete: true, Canonical: true}}
	observer := &refusingOnceObserver{err: control.ErrControlUnavailable}
	worker := &RouteWorker{
		Registry: registry, Source: source, Observer: observer, State: node.New("edge_1"),
		NodeID: "edge_1", ProcessEpoch: "edge_epoch_1", Carrier: &workerCarrierProbe{}, DurableAdmissions: admissions,
		Ready: func(context.Context, []route.RouteRule) error { return nil }, Pulse: make(chan time.Time), DrainTimeout: time.Second,
	}
	if err := worker.reconcile(context.Background()); !errors.Is(err, control.ErrControlUnavailable) {
		t.Fatalf("first try: %v", err)
	}
	row.ObservedState = "ready"
	source.snapshot.Routes = []control.RouteAssignment{row}
	if err := worker.reconcile(context.Background()); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if match, err := registry.Match(row.PublicHost, "/"); err != nil || match.Rule.ObservedState != "ready" {
		t.Errorf("served as %q, %v", match.Rule.ObservedState, err)
	}
}

type refusingOnceObserver struct{ err error }

func (o *refusingOnceObserver) ObserveRoutes(context.Context, string, []control.RouteObservation) error {
	err := o.err
	o.err = nil
	return err
}

// Every origin a web route can be stored with (tunnel_routes_origin_scheme_check) is served, a shared Inbox file too.
func TestEveryStoredOriginOfAWebRouteIsServed(t *testing.T) {
	publicKey, thumbprint := durableWorkerIdentity(t)
	var rows []control.RouteAssignment
	for _, scheme := range []string{"http", "https", "h2c", "unix", "file"} {
		a := durableWorkerAssignmentForTunnel(publicKey, thumbprint, scheme)
		a.Protocol, a.OriginScheme = "http", scheme
		rows = append(rows, a)
	}
	_, serving, _ := selectCanonicalAssignments(rows, "edge_1", "edge_epoch_1")
	if len(serving) != len(rows) {
		t.Errorf("%d of %d routes are served", len(serving), len(rows))
	}
	registry := newTestGenerationRegistry(t)
	if err := registry.StageGeneration(1, CanonicalRouteRules(rows)); err != nil {
		t.Errorf("the generation is refused: %v", err)
	}
}
