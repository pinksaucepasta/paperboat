package control

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// A control plane that does not answer reaches the tracker once per call streak, not once per request, and a
// success of that call ends its streak with one recovery record; another call failing meanwhile gets through once. What it
// answers with a failure is its own to report.
func TestControlOutageIsOneEventPerOperationStreak(t *testing.T) {
	var healthy, answers atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy.Load() && !strings.Contains(r.URL.Path, "ingress") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if answers.Load() {
			w.Header().Set("Request-Id", "req_1")
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		panic(http.ErrAbortHandler)
	}))
	defer server.Close()
	var recovered atomic.Int32
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", func(f reporting.Fault) {
		if f.StreakFailures > 0 {
			recovered.Add(1)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Credential: testControlCredential, Timeout: time.Minute, Client: server.Client(), ControlTrace: reporter.ControlTrace, ControlFailure: reporter.ControlFailure, ControlRecovered: reporter.ControlRecovered})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	answers.Store(true)
	for range 10 {
		if _, err := client.Heartbeat(ctx, NodeObservation{NodeID: "edge"}); err == nil {
			t.Fatal("heartbeat succeeded with a 500")
		}
	}
	if got := len(events()); got != 0 {
		t.Fatalf("ten answered with a 500: %d events, want 0", got)
	}
	answers.Store(false)
	for range 20 { // each is sent three times with its backoff, so 1000 of them took eleven minutes
		if _, err := client.Heartbeat(ctx, NodeObservation{NodeID: "edge"}); err == nil {
			t.Fatal("heartbeat succeeded during the outage")
		}
	}
	if got := len(events()); got != 1 {
		t.Fatalf("20 failed heartbeats: %d events, want 1", got)
	}
	for range 2 { // one lost request is no streak
		if _, err := client.IngressDecisions(ctx, "edge", "epoch_0001", "", nil); err == nil {
			t.Fatal("ingress succeeded during the outage")
		}
	}
	if got := len(events()); got != 2 {
		t.Fatalf("another operation's failure: %d events, want 2", got)
	}
	healthy.Store(true)
	for range 20 { // the ingress calls here still fail, and are resent like the ones above
		if _, err := client.Heartbeat(ctx, NodeObservation{NodeID: "edge"}); err != nil {
			t.Fatal(err)
		}
		client.IngressDecisions(ctx, "edge", "epoch_0001", "", nil)
	}
	if got, recoveries := len(events()), recovered.Load(); got != 2 || recoveries != 1 {
		t.Fatalf("after recovery: %d events, %d recoveries; want 2 and 1", got, recoveries)
	}
}
