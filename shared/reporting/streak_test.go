package reporting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
)

func recordingReporter(t *testing.T) (*Reporter, func() int, *[]Fault) {
	t.Helper()
	var local []Fault
	reporter, events, err := NewRecordingReporter("paperboat-edge", func(f Fault) { local = append(local, f) })
	if err != nil {
		t.Fatal(err)
	}
	return reporter, func() int { return len(events()) }, &local
}

func recoveries(local []Fault) (n int, failures uint64) {
	for _, f := range local {
		if f.Outcome == "success" && f.StreakFailures > 0 {
			n, failures = n+1, f.StreakFailures
		}
	}
	return n, failures
}

// A failure repeated 1000 times is one exception per streak, its recovery one local record; another failure still
// gets through meanwhile.
func TestFailStreakReportsOncePerStreak(t *testing.T) {
	reporter, events, local := recordingReporter(t)
	ctx := context.Background()
	broken := errors.New("route table rejected")
	for i := 0; i < 1000; i++ {
		reporter.FailStreak(ctx, "", "service_run", broken)
	}
	if got := events(); got != 1 {
		t.Fatalf("1000 failures of one streak: %d events, want 1", got)
	}
	if len(*local) != 1000 {
		t.Fatalf("every failure is still recorded locally: %d", len(*local))
	}
	reporter.FailStreak(ctx, "", "service_build", broken)
	if got := events(); got != 2 {
		t.Fatalf("an unrelated failure during the streak: %d events, want 2", got)
	}
	reporter.RecoverStreak("", "service_run")
	reporter.RecoverStreak("", "service_run")
	if n, failures := recoveries(*local); n != 1 || failures != 1000 {
		t.Fatalf("recoveries=%d failures=%d, want one record of 1000", n, failures)
	}
	for i := 0; i < 1000; i++ {
		reporter.FailStreak(ctx, "", "service_run", broken)
	}
	if got := events(); got != 3 {
		t.Fatalf("a new streak after recovery: %d events, want 3", got)
	}
}

// A network cause is reported too, since the dependency is ours, but only once it repeats: one blip is not a streak.
// A cancellation never counts.
func TestFailStreakReportsRepeatedNetworkCauseAndIgnoresCancel(t *testing.T) {
	reporter, events, _ := recordingReporter(t)
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		reporter.FailStreak(ctx, "", "service_run", context.Canceled)
	}
	timeout := os.ErrDeadlineExceeded
	reporter.FailStreak(ctx, "", "service_run", timeout)
	if got := events(); got != 0 {
		t.Fatalf("cancellations and one timeout: %d events, want 0", got)
	}
	reporter.RecoverStreak("", "service_run")
	reporter.FailStreak(ctx, "", "service_run", timeout)
	for i := 0; i < 1000; i++ {
		reporter.FailStreak(ctx, "", "service_run", timeout)
	}
	if got := events(); got != 1 {
		t.Fatalf("1001 timeouts in a row: %d events, want 1", got)
	}
}

// A control-plane call that keeps failing is one event per streak even while other calls succeed in between; its
// own success ends the streak.
func TestControlFailureStreakPerCall(t *testing.T) {
	reporter, events, local := recordingReporter(t)
	ctx := context.Background()
	failure := errors.New("control answered 500")
	for i := 0; i < 1000; i++ {
		reporter.ControlFailure(ctx, "/v1/edge/ingress", Reference(), failure)
		reporter.ControlRecovered("/v1/edge/nodes/heartbeat")
	}
	if got := events(); got != 1 {
		t.Fatalf("1000 failed requests interleaved with another call's successes: %d events, want 1", got)
	}
	reporter.ControlFailure(ctx, "/v1/trust/jwks", Reference(), failure)
	if got := events(); got != 2 {
		t.Fatalf("another call: %d events, want 2", got)
	}
	reporter.ControlRecovered("/v1/edge/ingress")
	if n, failures := recoveries(*local); n != 1 || failures != 1000 {
		t.Fatalf("recoveries=%d failures=%d", n, failures)
	}
}

// Wrapper-found 5xx: one event per server, status and code streak.
func TestHTTPFailureStreak(t *testing.T) {
	reporter, events, _ := recordingReporter(t)
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		reporter.HTTPFailure(ctx, httpaccess.Failure{Server: "relay_wss", Status: http.StatusInternalServerError})
	}
	reporter.HTTPFailure(ctx, httpaccess.Failure{Server: "relay_wss", Status: http.StatusBadGateway})
	if got := events(); got != 2 {
		t.Fatalf("1000 identical 500s and one 502: %d events, want 2", got)
	}
}

// A key with no success signal starts a new streak after a quiet spell; past the key bound, failing keys share one
// overflow streak (one report, not one per key), and quiet keys are forgotten.
func TestStreaksQuietSpellAndBound(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := &Streaks{now: func() time.Time { return now }}
	if !s.Fail("a", false) || s.Fail("a", false) {
		t.Fatal("first failure reports, the second does not")
	}
	now = now.Add(streakQuiet)
	if !s.Fail("a", false) {
		t.Fatal("a failure after a quiet spell starts a new streak")
	}
	reports := 0
	for round := 0; round < 3; round++ {
		for i := 0; i < 2*streakKeys; i++ {
			if s.Fail(fmt.Sprint("route_", i), false) {
				reports++
			}
		}
	}
	if reports != streakKeys || len(s.keys) != streakKeys+1 || int(s.failing.Load()) != len(s.keys) {
		t.Fatalf("reports=%d keys=%d failing=%d, want %d reports and the overflow key", reports, len(s.keys), s.failing.Load(), streakKeys)
	}
	now = now.Add(streakQuiet)
	s.Recover("unknown")
	if s.Failing() || len(s.keys) != 0 {
		t.Fatalf("quiet keys kept: %d", len(s.keys))
	}
}
