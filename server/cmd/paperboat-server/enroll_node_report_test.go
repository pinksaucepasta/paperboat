package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/jobmonitor"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

// enroll-node's claim endpoint answered its own 5xx to nothing. Now a streak of the same failure is one tracker event,
// however often the operator's panel retries the claim, and another failure still gets through.
func TestClaimEndpointFailureIsOneEventPerStreak(t *testing.T) {
	var events atomic.Int64
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"exception"`) {
			events.Add(1)
		}
	}))
	defer tracker.Close()
	reports, err := jobmonitor.New(jobmonitor.Config{Enabled: true, LogsOnly: true, DSN: strings.Replace(tracker.URL, "http://", "http://public@", 1) + "/1",
		Release: "enroll-test", Environment: "test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	report := claimFailureReporter(reports)
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		report(ctx, httpaccess.Failure{Server: "enroll_node", Status: http.StatusInternalServerError, Code: "config_store_failed"})
	}
	report(ctx, httpaccess.Failure{Server: "enroll_node", Status: http.StatusServiceUnavailable, Code: "claim_unavailable"})
	reports.Close() // sends what was captured
	if got := events.Load(); got != 2 {
		t.Fatalf("1000 failures of one kind and one of another: %d events, want 2", got)
	}
}
