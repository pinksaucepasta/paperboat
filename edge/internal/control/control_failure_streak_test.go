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

// A control plane that keeps failing reaches the tracker once per call streak, not once per request, and a
// success of that call ends its streak with one recovery record; another call failing meanwhile gets through once.
func TestControlOutageIsOneEventPerOperationStreak(t *testing.T) {
	var healthy atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if healthy.Load() && !strings.Contains(r.URL.Path, "ingress") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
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
	for i := 0; i < 1000; i++ {
		if _, err := client.Heartbeat(ctx, NodeObservation{NodeID: "edge"}); err == nil {
			t.Fatal("heartbeat succeeded during the outage")
		}
	}
	if got := len(events()); got != 1 {
		t.Fatalf("1000 failed heartbeats: %d events, want 1", got)
	}
	if _, err := client.IngressDecisions(ctx, "edge", "epoch_0001", ""); err == nil {
		t.Fatal("ingress succeeded during the outage")
	}
	if got := len(events()); got != 2 {
		t.Fatalf("another operation's failure: %d events, want 2", got)
	}
	healthy.Store(true)
	for i := 0; i < 1000; i++ {
		if _, err := client.Heartbeat(ctx, NodeObservation{NodeID: "edge"}); err != nil {
			t.Fatal(err)
		}
		client.IngressDecisions(ctx, "edge", "epoch_0001", "")
	}
	if got, recoveries := len(events()), recovered.Load(); got != 2 || recoveries != 1 {
		t.Fatalf("after recovery: %d events, %d recoveries; want 2 and 1", got, recoveries)
	}
}
