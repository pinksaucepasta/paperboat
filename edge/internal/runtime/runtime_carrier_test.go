package runtime

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type runtimeSourceFake struct {
	mu           sync.Mutex
	admissions   []runtimewire.Admission
	err          error
	observations []runtimewire.Observation
	reports      [][]runtimewire.Observation
	unsaved      []string // the answer to every report
	// runtimeUpdate, when set, answers runtime pulls.
	runtimeUpdate func(since string) control.AdmissionUpdate
	// tunnelChanges, when set, answers tunnel change requests.
	tunnelChanges func(ctx context.Context, since string, wait time.Duration) (runtimewire.TunnelChanges, error)
	pulls         int // RuntimeCarrierAdmissions calls, failed ones too
}

func (s *runtimeSourceFake) RuntimeCarrierAdmissions(_ context.Context, _, _, since string) (control.AdmissionUpdate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pulls++
	if s.runtimeUpdate != nil {
		return s.runtimeUpdate(since), s.err
	}
	return control.AdmissionUpdate{Complete: true, Admissions: append([]runtimewire.Admission(nil), s.admissions...)}, s.err
}

// pullsAfter waits for n more admission pulls to start: the worker pulls one at a time, so the pulls before the last
// have been fully handled by then. This is how a test asserts that nothing changed across pulls without a sleep.
func (s *runtimeSourceFake) pullsAfter(t *testing.T, n int) {
	t.Helper()
	s.mu.Lock()
	want := s.pulls + n
	s.mu.Unlock()
	waitRuntime(t, func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.pulls >= want })
}
func (s *runtimeSourceFake) TunnelChanges(ctx context.Context, _, _, since string, wait time.Duration) (runtimewire.TunnelChanges, error) {
	if s.tunnelChanges != nil {
		return s.tunnelChanges(ctx, since, wait)
	}
	<-ctx.Done()
	return runtimewire.TunnelChanges{}, ctx.Err()
}
func (s *runtimeSourceFake) ObserveRuntimeCarriers(_ context.Context, _, _ string, o []runtimewire.Observation) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observations = append(s.observations, o...)
	s.reports = append(s.reports, o)
	return s.unsaved, nil
}
func runtimeAdmission(t *testing.T) runtimewire.Admission {
	t.Helper()
	publicKey := make(ed25519.PublicKey, ed25519.PublicKeySize)
	for index := range publicKey {
		publicKey[index] = byte(index + 1)
	}
	digest := sha256.Sum256(publicKey)
	trust, err := newTestProcessCarrierServerTrust("edge_1", "edge_epoch_1", "edge.example.test", time.Now().UTC(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return runtimewire.Admission{Schema: runtimewire.Schema, Binding: runtimewire.Binding{AccountID: "account_1", HostID: "host_1", TunnelID: "tunnel_1", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 1, ConfigGeneration: 1, InstallationGeneration: 1, RouteID: "runtime_route", RouteGeneration: 1, EdgeNodeID: "edge_1", EdgeProcessEpoch: "edge_epoch_1", EdgeCarrierServerSPKISHA256: trust.SPKISHA256, EdgeCarrierServerCertificateChainPEM: trust.CertificateChainPEM, MachineIdentityPublicKey: base64.RawURLEncoding.EncodeToString(publicKey), MachineIdentityThumbprint: "sha256:" + base64.RawURLEncoding.EncodeToString(digest[:])}, AttachmentGeneration: 1, ConfigContentHash: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", EdgeEndpoints: []string{"h2://edge.example.test:7272", "h3://edge.example.test:7273"}, Hostname: "machine.runtime.example.test", RouteKind: runtimewire.RouteKind, RouteRevision: 1, ExpiresAt: time.Now().Add(time.Hour)}
}

// runtimeWaitBound bounds every wait for something that must happen: a wait returns the moment its condition holds, so a
// generous bound costs nothing when the machine is healthy and keeps a loaded CI runner from failing a correct run.
const runtimeWaitBound = 30 * time.Second

// runtimeExpiryHeadroom is how far ahead an admission that must expire mid-test is set: it must outlast the worker's
// start, first pull and carrier attach on a loaded runner.
const runtimeExpiryHeadroom = 4 * time.Second

func waitRuntime(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(runtimeWaitBound)
	for time.Now().Before(deadline) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("runtime carrier condition timed out")
}
func TestRuntimeCarrierReadinessRevocationExpiryAndRecovery(t *testing.T) {
	saved := reconnectGrace
	reconnectGrace = 200 * time.Millisecond // a revocation right after the outage waits out the grace
	defer func() { reconnectGrace = saved }()
	for _, mode := range []string{"revocation", "expiry", "disconnect"} {
		t.Run(mode, func(t *testing.T) {
			a := runtimeAdmission(t)
			if mode == "expiry" {
				a.ExpiresAt = time.Now().Add(runtimeExpiryHeadroom)
			}
			source := &runtimeSourceFake{admissions: []runtimewire.Admission{a}}
			expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: a.Binding.EdgeProcessEpoch})
			if err != nil {
				t.Fatal(err)
			}
			routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: a.Binding.EdgeProcessEpoch})
			if err != nil {
				t.Fatal(err)
			}
			w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Interval: 20 * time.Millisecond, Timeout: time.Second}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err = w.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := w.Shutdown(context.Background()); err != nil {
					t.Error(err)
				}
			}()
			waitRuntime(t, func() bool { return len(expected.Snapshot()) == 1 })
			source.mu.Lock()
			for _, o := range source.observations {
				if o.Ready {
					t.Error("ready before carrier attached")
				}
			}
			source.mu.Unlock()
			ea, err := control.ExpectedRuntimeAdmissionOnNode(a, a.Binding.EdgeNodeID, a.Binding.EdgeProcessEpoch, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			server := newTestCarrierServer(t, ea.Identity)
			done := make(chan error, 1)
			go func() { done <- w.Handle(ctx, server) }()
			waitRuntime(t, func() bool {
				source.mu.Lock()
				defer source.mu.Unlock()
				for _, o := range source.observations {
					if o.Ready {
						return true
					}
				}
				return false
			})
			source.mu.Lock()
			source.err = errors.New("control unavailable")
			source.mu.Unlock()
			source.pullsAfter(t, 3) // three failed pulls, not 60 ms of them
			if routes.Len() != 1 {
				t.Fatal("failed pull removed valid route")
			}
			if mode == "expiry" {
				waitRuntime(t, func() bool { return time.Now().After(a.ExpiresAt) })
				source.pullsAfter(t, 3) // three failed pulls past the expiry
				if routes.Len() != 1 {
					t.Fatal("admitted runtime carrier expired during authority outage")
				}
			}
			switch mode {
			case "revocation", "expiry":
				source.mu.Lock()
				source.err = nil
				source.admissions = nil
				source.mu.Unlock()
			case "disconnect":
				_ = server.Close()
			}
			waitRuntime(t, func() bool { return routes.Len() == 0 })
			if mode == "disconnect" {
				source.mu.Lock()
				source.err = nil
				source.mu.Unlock()
				second := newTestCarrierServer(t, ea.Identity)
				secondDone := make(chan error, 1)
				go func() { secondDone <- w.Handle(ctx, second) }()
				waitRuntime(t, func() bool { return routes.Len() == 1 })
				_ = second.Close()
				select {
				case <-secondDone:
				case <-time.After(runtimeWaitBound):
					t.Fatal("replacement handler leaked")
				}
			}
			_ = server.Close()
			select {
			case <-done:
			case <-time.After(runtimeWaitBound):
				t.Fatal("handler leaked")
			}
		})
	}
}

// L42 (staging drill F21-17): after a control outage the first answer may omit carriers that still serve (the
// reconnecting edge's pull raced its heartbeat). An omitted route keeps serving through reconnectGrace and is
// detached only when the confirming pull still omits it; one the confirming pull lists again never drops.
func TestRuntimeCarrierKeepsOmittedRoutesThroughReconnectGrace(t *testing.T) {
	saved := reconnectGrace
	reconnectGrace = 400 * time.Millisecond
	defer func() { reconnectGrace = saved }()
	for _, mode := range []string{"restored", "confirmed_missing", "flapping"} {
		t.Run(mode, func(t *testing.T) {
			a := runtimeAdmission(t)
			source := &runtimeSourceFake{admissions: []runtimewire.Admission{a}}
			expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: a.Binding.EdgeProcessEpoch})
			if err != nil {
				t.Fatal(err)
			}
			routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: a.Binding.EdgeProcessEpoch})
			if err != nil {
				t.Fatal(err)
			}
			w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Interval: 20 * time.Millisecond, Timeout: time.Second}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if err = w.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = w.Shutdown(context.Background()) }()
			waitRuntime(t, func() bool { return len(expected.Snapshot()) == 1 })
			ea, err := control.ExpectedRuntimeAdmissionOnNode(a, a.Binding.EdgeNodeID, a.Binding.EdgeProcessEpoch, "", time.Now())
			if err != nil {
				t.Fatal(err)
			}
			server := newTestCarrierServer(t, ea.Identity)
			defer server.Close()
			go func() { _ = w.Handle(ctx, server) }()
			waitRuntime(t, func() bool { return routes.Len() == 1 })
			source.mu.Lock()
			source.err = errors.New("control unavailable")
			source.mu.Unlock()
			source.pullsAfter(t, 2)
			// Control is back, but its first answers omit the carrier.
			source.mu.Lock()
			source.err = nil
			source.admissions = nil
			source.mu.Unlock()
			recovered := time.Now()
			if mode == "flapping" {
				// Control keeps failing mid-grace: every failure reopens the grace, but the omitted route is
				// still detached once reconnectGrace has passed since it was first omitted.
				stop := make(chan struct{})
				defer close(stop)
				go func() {
					for fail := true; ; fail = !fail {
						select {
						case <-stop:
							return
						case <-time.After(30 * time.Millisecond):
						}
						source.mu.Lock()
						if fail {
							source.err = errors.New("control unavailable")
						} else {
							source.err = nil
						}
						source.mu.Unlock()
					}
				}()
				waitRuntime(t, func() bool { return routes.Len() == 0 })
				if held := time.Since(recovered); held < reconnectGrace || held > 4*reconnectGrace {
					t.Fatalf("a flapping control plane held an omitted route %v, want about %v", held, reconnectGrace)
				}
				return
			}
			for time.Since(recovered) < reconnectGrace/2 {
				if routes.Len() != 1 {
					t.Fatal("the first answers after a control outage detached a serving route")
				}
				time.Sleep(10 * time.Millisecond)
			}
			if mode == "restored" {
				source.mu.Lock()
				source.admissions = []runtimewire.Admission{a}
				source.mu.Unlock()
				source.pullsAfter(t, 2)
				waitRuntime(t, func() bool { return time.Since(recovered) > 2*reconnectGrace })
				source.pullsAfter(t, 2)
				if routes.Len() != 1 {
					t.Fatal("a route the confirming pull lists again was detached")
				}
				return
			}
			waitRuntime(t, func() bool { return routes.Len() == 0 })
			if held := time.Since(recovered); held < reconnectGrace || held > 4*reconnectGrace {
				t.Fatalf("an omitted route was held %v after the outage, want about %v", held, reconnectGrace)
			}
		})
	}
}

// Audit T10: when the host sends a goaway on its runtime carrier, its routes stay (the transport
// prefers another live carrier of the route and uses this one only while it is the last, so a
// worker handover loses no request) and the edge keeps the carrier until the host closes it.
func TestRuntimeCarrierRoutesStayOnHostGoaway(t *testing.T) {
	a := runtimeAdmission(t)
	source := &runtimeSourceFake{admissions: []runtimewire.Admission{a}}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Interval: 20 * time.Millisecond, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return len(expected.Snapshot()) == 1 })
	ea, err := control.ExpectedRuntimeAdmissionOnNode(a, a.Binding.EdgeNodeID, a.Binding.EdgeProcessEpoch, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	session := newTestCarrierSession()
	session.inbound = make(chan datacarrier.StreamLink, 1)
	config := datacarrier.DefaultConfig()
	config.Identity = ea.Identity
	config.Authorize = datacarrier.AuthorizerFunc(func(context.Context, datacarrier.Identity, datacarrier.StreamOpen) error { return nil })
	server, err := datacarrier.NewServerWithSession(context.Background(), session, config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	done := make(chan error, 1)
	go func() { done <- w.Handle(ctx, server) }()
	waitRuntime(t, func() bool { return routes.Len() == 1 })

	edgeEnd, hostEnd := net.Pipe()
	session.inbound <- edgeEnd
	id := ea.Identity
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: id.AccountID, TunnelID: id.TunnelID, ConnectorID: id.ConnectorID, SessionID: id.SessionID, ProcessGeneration: id.ProcessGeneration, Generation: id.Generation, RouteID: a.Binding.RouteID, RequestID: "request_goaway", Kind: connectorprotocol.Goaway}
	if err := connectorprotocol.WriteStreamOpen(hostEnd, open); err != nil {
		t.Fatal(err)
	}
	// A short goaway (whole seconds on the wire): the carrier stays open past it, as a shared
	// carrier the agent keeps using does (audit T10, prod 2026-10-26).
	if err := connectorprotocol.WriteGoawayNotice(hostEnd, connectorprotocol.GoawayHostDraining, time.Now().Add(runtimeExpiryHeadroom)); err != nil {
		t.Fatal(err)
	}
	_ = hostEnd.Close()
	waitRuntime(t, server.DrainingNow)
	if routes.Len() != 1 {
		t.Fatal("a goaway detached the routes of a carrier that still serves")
	}
	// The goaway ends while the carrier is still open: it is a normal carrier again.
	for deadline := time.Now().Add(runtimeWaitBound); server.DrainingNow(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the goaway did not end on a carrier that is still open")
		}
	}
	// The whole goaway has run its course: the handler must not have left during it.
	select {
	case err := <-done:
		t.Fatalf("handler left before the host closed its carrier: %v", err)
	default:
	}
	if routes.Len() != 1 {
		t.Fatal("routes left when the goaway ended")
	}
	_ = server.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("handler after the carrier closed: %v", err)
		}
	case <-time.After(runtimeWaitBound):
		t.Fatal("handler kept a closed carrier")
	}
}

// A carrier that matched no admission asks for a pull; the pull it waits for starts after it asked,
// concurrent asks share one pull, and asks are paced to one pull per missPullInterval.
func TestRuntimeCarrierRequestPullCoalescesAndSeesNewAdmissions(t *testing.T) {
	a := runtimeAdmission(t)
	source := &runtimeSourceFake{}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Interval: 5 * time.Minute, Timeout: time.Second}
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	first, second := w.RequestPull(), w.RequestPull()
	if first != second {
		t.Fatal("concurrent pull requests did not share one pull")
	}
	<-first
	source.mu.Lock()
	source.admissions = []runtimewire.Admission{a}
	source.mu.Unlock()
	asked := time.Now()
	select {
	case <-w.RequestPull():
	case <-time.After(runtimeWaitBound):
		t.Fatal("requested pull did not finish")
	}
	if len(expected.Snapshot()) != 1 {
		t.Fatal("the requested pull did not install the admission issued before the request")
	}
	if waited := time.Since(asked); waited < missPullInterval/2 {
		t.Fatalf("second requested pull ran after %v, want it paced to about %v", waited, missPullInterval)
	}
}

func TestAttachFailureOfAClosingRegistryIsNotARefusal(t *testing.T) {
	if attachFailureIsRefusal(edgehttp.ErrRuntimeRouteRegistryClosed) || attachFailureIsRefusal(fmt.Errorf("attach: %w", edgehttp.ErrRuntimeRouteRegistryClosed)) {
		t.Fatal("a registry closed by shutdown was logged as a refusal")
	}
	if !attachFailureIsRefusal(errors.New("route conflict")) {
		t.Fatal("a real refusal is no longer logged")
	}
}

// An edge reports a carrier once, again when it changes or the server did not store it, and nothing in between.
func TestRuntimeCarrierReportsOnlyChanges(t *testing.T) {
	a := runtimeAdmission(t)
	source := &runtimeSourceFake{admissions: []runtimewire.Admission{a}, unsaved: []string{a.Binding.RouteID}}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: a.Binding.EdgeProcessEpoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Interval: time.Minute, Timeout: time.Second}
	tick := func(want int, why string) {
		t.Helper()
		source.reports = nil
		if err := w.reconcile(context.Background(), nil); err != nil {
			t.Fatal(err)
		}
		got := -1 // no request
		if len(source.reports) == 1 {
			got = len(source.reports[0])
		}
		if len(source.reports) > 1 || got != want {
			t.Fatalf("%s: reports %v, want %d observations (-1: no request)", why, source.reports, want)
		}
	}
	tick(1, "first report")
	source.unsaved = nil
	tick(1, "the server did not store it")
	tick(-1, "nothing changed")
	w.reportedAt = w.reportedAt.Add(-reportEvery)
	tick(0, "still reporting")
	a.AttachmentGeneration++
	source.admissions = []runtimewire.Admission{a}
	tick(1, "a new attachment")
	tick(-1, "stored")
	w.fullReportAt = w.fullReportAt.Add(-fullReportEvery)
	tick(1, "everything again")
	source.err = errors.New("control unavailable")
	_ = w.reconcile(context.Background(), nil)
	source.err = nil
	tick(1, "after an outage")
}

// After the first full set the runtime pull sends its cursor and applies what changed: a new carrier appears, a
// removed one goes, the rest stay with the answer's deadline. A failed pull asks for the full set again.
func TestRuntimePullAppliesChanges(t *testing.T) {
	first := runtimeAdmission(t)
	second := first
	second.Binding.RouteID, second.Hostname = "runtime_route_2", "second.runtime.example.test"
	var sinces []string
	source := &runtimeSourceFake{}
	source.runtimeUpdate = func(since string) control.AdmissionUpdate {
		sinces = append(sinces, since)
		switch since {
		case "":
			return control.AdmissionUpdate{Complete: true, Admissions: []runtimewire.Admission{first}, Cursor: "one"}
		case "one":
			return control.AdmissionUpdate{Admissions: []runtimewire.Admission{second}, Cursor: "two", ExpiresAt: time.Now().Add(time.Hour)}
		}
		return control.AdmissionUpdate{Removed: []string{first.Binding.RouteID}, Cursor: "three", ExpiresAt: time.Now().Add(2 * time.Hour)}
	}
	epoch := first.Binding.EdgeProcessEpoch
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: first.Binding.EdgeNodeID, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: runtimeRoutes(t, epoch), Timeout: time.Second}
	routes := func() (out []string) {
		for _, a := range w.runtimeSet {
			out = append(out, a.Binding.RouteID)
		}
		return out
	}
	for i, want := range [][]string{{first.Binding.RouteID}, {first.Binding.RouteID, "runtime_route_2"}, {"runtime_route_2"}} {
		if err := w.reconcile(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if got := routes(); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("after pull %d the edge holds %v, want %v", i+1, got, want)
		}
	}
	if left := time.Until(w.runtimeSet[0].ExpiresAt); left < 100*time.Minute {
		t.Fatalf("a kept carrier expires in %s, want the last answer's deadline", left)
	}
	source.err = context.DeadlineExceeded
	_ = w.reconcile(t.Context(), nil)
	source.err = nil
	if err := w.reconcile(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(sinces) != "[ one two three ]" {
		t.Fatalf("cursors sent = %q, want the full set first and again after the failed pull", sinces)
	}
}

// A replacement edge process takes over only once it has applied its first runtime admissions; a request in that window
// is still served by the serving process.
func TestRuntimeCarrierWorkerIsWarmOnlyAfterTheFirstPull(t *testing.T) {
	a := runtimeAdmission(t)
	release := make(chan struct{})
	source := &runtimeSourceFake{}
	source.runtimeUpdate = func(string) control.AdmissionUpdate {
		<-release
		return control.AdmissionUpdate{Complete: true, Admissions: []runtimewire.Admission{a}}
	}
	epoch := a.Binding.EdgeProcessEpoch
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: a.Binding.EdgeNodeID, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: runtimeRoutes(t, epoch), Interval: 5 * time.Minute, Timeout: 5 * time.Second}
	if err := w.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	select {
	case <-w.Pulled():
		t.Fatal("warm before the first pull was applied")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case <-w.Pulled():
	case <-time.After(runtimeWaitBound):
		t.Fatal("not warm after the first pull was applied")
	}
	if len(expected.Snapshot()) != 1 {
		t.Fatal("warm without the pulled admission")
	}
}

func runtimeRoutes(t *testing.T, epoch string) *edgehttp.RuntimeRouteRegistry {
	t.Helper()
	r, err := edgehttp.NewRuntimeRouteRegistry(edgehttp.RuntimeRouteRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}
