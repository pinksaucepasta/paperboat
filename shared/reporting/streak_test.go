package reporting

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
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
	failure := errors.New("control sent no lease")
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

// What the server answered with a failure is the server's to report: a node records it and sends nothing. No answer is the node's.
func TestControlFailureTheServerAnsweredIsNotReportedAgain(t *testing.T) {
	reporter, events, local := recordingReporter(t)
	ctx := context.Background()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable} {
		for range 10 {
			reporter.ControlFailure(ctx, "relay_control", Reference(), fmt.Errorf("control request: %w", answeredWith{status, true}))
		}
	}
	if got := events(); got != 0 || len(*local) != 30 {
		t.Fatalf("30 answered failures: %d events and %d local records, want 0 and 30", got, len(*local))
	}
	for range 10 {
		reporter.ControlFailure(ctx, "/v1/edge/ingress", Reference(), os.ErrDeadlineExceeded)
	}
	if got := events(); got != 1 {
		t.Fatalf("a server that does not answer: %d events, want 1", got)
	}
	for range 10 {
		reporter.ControlFailure(ctx, "relay_control", Reference(), answeredWith{http.StatusBadGateway, false})
	}
	if got := events(); got != 2 {
		t.Fatalf("a proxy's 502 while the server is down: %d events, want 2", got)
	}
}

type answeredWith struct {
	status   int
	byServer bool
}

func (answeredWith) Error() string              { return "the server refused" }
func (a answeredWith) DiagnosticStatus() int    { return a.status }
func (a answeredWith) DiagnosticAnswered() bool { return a.byServer }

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
	if !s.Fail("a", "", false, true).Raise || s.Fail("a", "", false, true).Raise {
		t.Fatal("first failure reports, the second does not")
	}
	now = now.Add(streakQuiet)
	if !s.Fail("a", "", false, true).Raise {
		t.Fatal("a failure after a quiet spell starts a new streak")
	}
	reports := 0
	for round := 0; round < 3; round++ {
		for i := 0; i < 2*streakKeys; i++ {
			if s.Fail(fmt.Sprint("route_", i), "", false, true).Raise {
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

// One streak records each kind once, at most streakKinds kinds plus one overflow record, and raises at most
// streakExceptions; its recovery carries the first sent failure; a quiet spell resets all of it.
func TestStreaksKindsExceptionsAndRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := &Streaks{now: func() time.Time { return now }}
	records, raised := 0, 0
	for round := 0; round < 3; round++ {
		for i := 0; i < 20; i++ {
			f := s.Fail("loop", fmt.Sprint("kind_", i), false, i != 0)
			if f.Record {
				records++
				f.Keep(i, f.Raise)
			}
			if f.Raise {
				raised++
			}
		}
	}
	if records != streakKinds+1 || raised != streakExceptions {
		t.Fatalf("records=%d raised=%d, want %d and %d", records, raised, streakKinds+1, streakExceptions)
	}
	if end := s.Recover("loop"); end.Failures != 60 || end.First != 1 || !end.Sent {
		t.Fatalf("recovery = %+v, want 60 failures and the first sent failure (kind 1)", end)
	}
	if end := s.Recover("loop"); end.Failures != 0 || end.First != nil {
		t.Fatalf("a streak ends once: %+v", end)
	}
	for i := 0; i < streakKinds; i++ {
		f := s.Fail("loop", fmt.Sprint("kind_", i), false, true)
		f.Keep(i, f.Raise)
	}
	now = now.Add(streakQuiet)
	if f := s.Fail("loop", "kind_0", false, true); !f.Record || !f.Raise {
		t.Fatal("a quiet spell did not reset the streak's kinds and exceptions")
	}
	if end := s.Recover("loop"); end.Failures != 1 || end.First != nil || end.Sent {
		t.Fatalf("a quiet spell kept the old streak's failure: %+v", end)
	}
}

// allEvents is recordingReporter with every event it would send, recoveries included.
func allEvents(t *testing.T) (*Reporter, func() []*sentry.Event) {
	t.Helper()
	reporter, _, err := NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	recorder := reporter.client.Options().Transport.(*eventRecorder)
	return reporter, func() []*sentry.Event {
		recorder.mu.Lock()
		defer recorder.mu.Unlock()
		return slices.Clone(recorder.events)
	}
}

// A failure repeated 1000 times sends one exception, and its end one info event in the same issue (the same
// exception and stack); a second success sends nothing, and a streak whose failure was never sent sends no recovery.
func TestRecoverStreakSendsOneRecoveryGroupedWithFailure(t *testing.T) {
	reporter, events := allEvents(t)
	ctx := context.Background()
	for i := 0; i < 1000; i++ {
		reporter.FailStreak(ctx, "", "service_run", errors.New("route table rejected"))
	}
	reporter.RecoverStreak("", "service_run")
	reporter.RecoverStreak("", "service_run")
	got := events()
	if len(got) != 2 {
		t.Fatalf("1000 failures and their recovery: %d events, want 1 failure and 1 recovery", len(got))
	}
	failure, recovery := got[0], got[1]
	if failure.Level != sentry.LevelError || failure.Tags["outcome"] != "failed" {
		t.Fatalf("failure event: level=%s tags=%v", failure.Level, failure.Tags)
	}
	if recovery.Level != sentry.LevelInfo || recovery.Tags["outcome"] != "success" || recovery.Tags["support_reference"] != failure.Tags["support_reference"] || recovery.EventID == failure.EventID {
		t.Fatalf("recovery is not an info event of the failure: level=%s tags=%v", recovery.Level, recovery.Tags)
	}
	if len(recovery.Exception) != 1 || recovery.Exception[0].Type != failure.Exception[0].Type || recovery.Exception[0].Value != failure.Exception[0].Value || !reflect.DeepEqual(recovery.Exception[0].Stacktrace.Frames, failure.Exception[0].Stacktrace.Frames) {
		t.Fatalf("recovery does not carry the failure's exception and stack: %+v vs %+v", recovery.Exception, failure.Exception)
	}
	reporter.FailStreak(ctx, "", "service_run", os.ErrDeadlineExceeded)
	reporter.RecoverStreak("", "service_run")
	if len(events()) != 2 {
		t.Fatalf("a streak whose failure was not sent sent a recovery: %d events", len(events()))
	}
}

// The event filter newly admits only a recovery: outcome success at info level with its failure's exception.
func TestSanitizeAdmitsRecoveryAndNothingElseNew(t *testing.T) {
	base := func(outcome string, level sentry.Level, exception bool) *sentry.Event {
		event := &sentry.Event{Level: level, Tags: map[string]string{
			"operation": "service_lifecycle", "stage": "serve", "code": "service_failed", "cause": "internal",
			"error_type": "error", "outcome": outcome, "support_reference": Reference(),
		}}
		if exception {
			event.Exception = []sentry.Exception{{Type: "service_failed", Value: "internal", Stacktrace: &sentry.Stacktrace{Frames: []sentry.Frame{{Function: "run", Module: "main", Filename: "main.go", Lineno: 7, InApp: true}}}}}
		}
		return event
	}
	out := sanitize(base("success", sentry.LevelInfo, true), "paperboat-edge", "release")
	if out == nil || out.Level != sentry.LevelInfo || out.Tags["outcome"] != "success" || len(out.Exception) != 1 || len(out.Exception[0].Stacktrace.Frames) != 1 {
		t.Fatalf("a recovery did not pass with its exception: %+v", out)
	}
	logShaped := base("success", sentry.LevelInfo, true)
	logShaped.Tags["code"] = logCode
	for _, event := range []*sentry.Event{
		logShaped, base("success", sentry.LevelInfo, false), base("success", sentry.LevelError, true), base("success", sentry.LevelWarning, true),
		base("state_change", sentry.LevelInfo, true), base("state_change", sentry.LevelError, true),
	} {
		if out := sanitize(event, "paperboat-edge", "release"); out != nil {
			t.Fatalf("outcome %s at %s (exception %v) passed the filter", event.Tags["outcome"], event.Level, len(event.Exception) > 0)
		}
	}
	if out := sanitize(base("canceled", sentry.LevelInfo, true), "paperboat-edge", "release"); out == nil || len(out.Exception) != 0 {
		t.Fatalf("a canceled event changed: %+v", out)
	}
}

// A loop that ends its streaks by Recover keeps one streak across a backoff longer than the quiet spell.
func TestStreaksFailUntilRecoveredIgnoresQuietSpell(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	s := &Streaks{now: func() time.Time { return now }}
	reports := 0
	for i := 0; i < 1000; i++ {
		if s.FailUntilRecovered("", "pull", true).Raise {
			reports++
		}
		now = now.Add(15 * time.Minute)
	}
	if end := s.Recover(""); reports != 1 || end.Failures != 1000 {
		t.Fatalf("reports=%d failures=%d, want 1 report of 1000 failures", reports, end.Failures)
	}
}
