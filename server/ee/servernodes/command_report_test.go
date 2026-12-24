package servernodes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/jobmonitor"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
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
	// The failed claim server and a goroutine panic (ReportGoroutinePanics) are each one event of their own.
	reports.Capture("service_lifecycle", "service_error", "service_failed", errors.New("serve the claim endpoint: listener closed"))
	reports.Capture("service_lifecycle", "worker_exit", "panic", supportreport.ErrPanic)
	reports.Close() // sends what was captured
	if got := events.Load(); got != 4 {
		t.Fatalf("1000 failures of one kind, one of another, a failed server and a panic: %d events, want 4", got)
	}
}
