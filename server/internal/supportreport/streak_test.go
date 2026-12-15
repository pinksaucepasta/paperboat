package supportreport

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// CountingHandler counts records by level and message; tests use it as slog's default to count what a failure path
// sends (an Error record without a bound reporter is what the log bridge turns into a tracker event).
type countingHandler struct {
	mu     sync.Mutex
	counts map[string]int
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.counts[r.Level.String()+" "+r.Message]++
	return nil
}
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countingHandler) WithGroup(string) slog.Handler      { return h }

func (h *countingHandler) count(key string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.counts[key]
}

// A failure repeated 1000 times is captured once per streak; its end is one info record; another key still gets through.
func TestCaptureStreakOncePerStreak(t *testing.T) {
	h := &countingHandler{counts: map[string]int{}}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	var streaks reporting.Streaks
	ctx := context.Background()
	broken := errors.New("database refused the lookup")
	for streak := 1; streak <= 2; streak++ {
		captured := 0
		for i := 0; i < 1000; i++ {
			if CaptureStreak(ctx, &streaks, "a", "service_lifecycle", "service_error", "service_failed", broken) {
				captured++
			}
		}
		if captured != 1 || h.count("ERROR operation failed") != streak {
			t.Fatalf("streak %d: captured %d, error records %d", streak, captured, h.count("ERROR operation failed"))
		}
		if EndStreak(ctx, &streaks, "a", "service_lifecycle") != 1000 || EndStreak(ctx, &streaks, "a", "service_lifecycle") != 0 {
			t.Fatal("a streak ends once, with its failure count")
		}
	}
	if !CaptureStreak(ctx, &streaks, "b", "service_lifecycle", "service_error", "service_failed", broken) {
		t.Fatal("another key's failure was held back")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if CaptureStreak(canceled, &streaks, "c", "service_lifecycle", "service_error", "service_failed", broken) {
		t.Fatal("a canceled request counted as a failure")
	}
	if h.count("INFO failure streak ended") != 2 {
		t.Fatalf("recovery records %d, want 2", h.count("INFO failure streak ended"))
	}
}

// With a bound reporter, a failure repeated 1000 times sends one exception and its end one info event in the same
// issue (same exception, stack and fingerprint); a second end sends nothing, nor does the end of a streak whose
// failure had no reporter to send it.
func TestEndStreakSendsOneRecoveryGroupedWithFailure(t *testing.T) {
	service, transport, bridge, logger := loggedService(t)
	ctx := service.Context(context.Background(), NewReference())
	var streaks reporting.Streaks
	broken := errors.New("database refused the lookup")
	for i := 0; i < 1000; i++ {
		CaptureStreak(ctx, &streaks, "a", "service_lifecycle", "service_error", "service_failed", broken)
	}
	drain(t, service, transport, bridge)
	if EndStreak(ctx, &streaks, "a", "service_lifecycle") != 1000 || EndStreak(ctx, &streaks, "a", "service_lifecycle") != 0 {
		t.Fatal("a streak ends once, with its failure count")
	}
	events := drain(t, service, transport, bridge)
	if len(events) != 2 {
		t.Fatalf("1000 failures and their end: %d events, want 1 failure and 1 recovery", len(events))
	}
	failure, recovery := events[0], events[1]
	if failure.Level != sentry.LevelError || failure.Tags["outcome"] != "failed" {
		t.Fatalf("failure event: level=%s tags=%v", failure.Level, failure.Tags)
	}
	if recovery.Level != sentry.LevelInfo || recovery.Tags["outcome"] != "success" || recovery.Tags["support_reference"] != failure.Tags["support_reference"] || recovery.EventID == failure.EventID || !slices.Equal(recovery.Fingerprint, failure.Fingerprint) {
		t.Fatalf("recovery is not an info event in the failure's group: level=%s tags=%v fingerprint=%v want %v", recovery.Level, recovery.Tags, recovery.Fingerprint, failure.Fingerprint)
	}
	if len(recovery.Exception) != 1 || recovery.Exception[0].Type != failure.Exception[0].Type || recovery.Exception[0].Value != failure.Exception[0].Value || len(recovery.Exception[0].Stacktrace.Frames) == 0 || !reflect.DeepEqual(recovery.Exception[0].Stacktrace.Frames, failure.Exception[0].Stacktrace.Frames) {
		t.Fatalf("recovery does not carry the failure's exception and stack: %+v vs %+v", recovery.Exception, failure.Exception)
	}
	// A streak that ends before its failure's event went out sends no recovery.
	CaptureStreak(ctx, &streaks, "c", "service_lifecycle", "service_error", "service_failed", broken)
	EndStreak(ctx, &streaks, "c", "service_lifecycle")
	if got := len(drain(t, service, transport, bridge)); got != 3 {
		t.Fatalf("a streak ended before its failure was sent: %d events, want its failure only (3)", got)
	}
	// Without a bound reporter the failure goes out through the log bridge; its end stays a log record.
	previous := slog.Default()
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(previous) })
	CaptureStreak(context.Background(), &streaks, "b", "service_lifecycle", "service_error", "service_failed", broken)
	EndStreak(context.Background(), &streaks, "b", "service_lifecycle")
	if got := len(drain(t, service, transport, bridge)); got != 4 {
		t.Fatalf("an unbound streak: %d events, want its log event and no recovery (4)", got)
	}
}

// The event filter changes only a recovery's level: success at info severity with an exception is an info event;
// a failure stays an error event, and success without an exception is not made info.
func TestSanitizeLevelsRecoveryOnly(t *testing.T) {
	fault := ProjectFaultWithStack(context.Background(), "paperboat-server", "service_lifecycle", "service_error", "service_failed", errors.New("x"), sentry.NewStacktrace())
	fault.SupportReference = NewReference()
	if event := NewFaultEvent(fault, sentry.NewStacktrace()); event == nil || event.Level != sentry.LevelError {
		t.Fatalf("failure event: %+v", event)
	}
	fault.Outcome, fault.Severity = "success", "info"
	event := NewFaultEvent(fault, sentry.NewStacktrace())
	if event == nil || event.Level != sentry.LevelInfo || len(event.Exception) != 1 {
		t.Fatalf("recovery event: %+v", event)
	}
	event.Exception = nil
	if out := SanitizeFaultEvent(event); out == nil || out.Level != sentry.LevelError {
		t.Fatalf("success without an exception changed level: %+v", out)
	}
	fault.Severity = "error"
	if event := NewFaultEvent(fault, sentry.NewStacktrace()); event == nil || event.Level != sentry.LevelError {
		t.Fatalf("success at error severity changed level: %+v", event)
	}
	fault.Severity, fault.Code = "info", logCode
	if event := NewFaultEvent(fault, sentry.NewStacktrace()); event != nil && event.Level == sentry.LevelInfo {
		t.Fatalf("a log-shaped success event was made a recovery: %+v", event)
	}
}
