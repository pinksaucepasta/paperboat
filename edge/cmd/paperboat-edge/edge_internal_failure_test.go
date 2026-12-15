package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// The edge's own failures (a broken configuration or state answered 503) are one tracker event per streak of their
// stage, not one per visitor; another stage still gets through, and other failures are not taken for them.
func TestEdgeInternalFailureIsOneEventPerStage(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conflict := reporting.InternalFailure{Stage: "route_match", Err: errors.New("route match is ambiguous")}
	for i := 0; i < 1000; i++ {
		if !reportInternalFailure(ctx, reporter, conflict) {
			t.Fatal("an internal failure was not taken as one")
		}
	}
	if got := len(events()); got != 1 {
		t.Fatalf("1000 internal failures: %d events, want 1", got)
	}
	reportInternalFailure(ctx, reporter, reporting.InternalFailure{Stage: "inspector_access", Err: errors.New("the inspector is not configured")})
	if got := len(events()); got != 2 {
		t.Fatalf("another stage: %d events, want 2", got)
	}
	if reportInternalFailure(ctx, reporter, errors.New("an app's upstream failed")) || len(events()) != 2 {
		t.Fatal("a failure that is not the edge's own was reported as one")
	}
}

// Our own service behind a public route failing is one event per streak of its upstream; its recovery ends the
// streak, so the next outage is reported again.
func TestPublicRouteUpstreamFailureIsOneEventPerStreak(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	var failing atomic.Bool
	failing.Store(true)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	upstream.Config.ErrorLog = log.New(io.Discard, "", 0)
	upstream.Start()
	defer upstream.Close()
	handler := publicIngressHandler([]config.PublicRoute{{Host: "public.example.test", Upstream: strings.TrimPrefix(upstream.URL, "http://")}}, "infra.example.test", "127.0.0.1:1", http.NotFoundHandler(), reporter)
	request := func() int {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://public.example.test/", nil))
		return response.Code
	}
	for i := 0; i < 1000; i++ {
		if status := request(); status != http.StatusBadGateway {
			t.Fatalf("failing upstream: status %d", status)
		}
	}
	if got := len(events()); got != 1 {
		t.Fatalf("1000 failed requests: %d events, want 1", got)
	}
	failing.Store(false)
	if status := request(); status != http.StatusNoContent {
		t.Fatalf("recovered upstream: status %d", status)
	}
	failing.Store(true)
	request() // a dropped connection is a network cause: its streak is reported at the second failure in a row
	request()
	if got := len(events()); got != 2 {
		t.Fatalf("an outage after recovery: %d events, want 2", got)
	}
}
