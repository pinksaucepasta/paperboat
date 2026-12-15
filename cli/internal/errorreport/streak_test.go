package errorreport

import (
	"context"
	"errors"
	"slices"
	"syscall"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type streakAnswer int

func (s streakAnswer) Error() string         { return "server answered" }
func (s streakAnswer) DiagnosticStatus() int { return int(s) }

func streakReporter(t *testing.T) *recordingTransport {
	t.Helper()
	transport := &recordingTransport{}
	restore := Install(newSignalReporter("https://public@example.invalid/1", "paperboat-test", transport, false, false, 0))
	t.Cleanup(restore)
	return transport
}

// A loop failing the same way for 1000 attempts sends one event; another kind of failure in the same streak still
// gets through; the first success sends one recovery in the failure's group; a second success sends nothing.
func TestStreakReportsOncePerFailureKindAndOneRecovery(t *testing.T) {
	transport := streakReporter(t)
	streak := Streak{Component: "paperboat-daemon", Operation: "revocation_refresh", Code: "control_request_failed"}
	broken := errors.New("PRIVATE document refused")
	for range 1000 {
		streak.Fail(t.Context(), "control_request", broken)
	}
	if len(transport.events) != 1 {
		t.Fatalf("1000 identical failures sent %d events, want 1", len(transport.events))
	}
	failure := transport.events[0]
	if failure.Level != sentry.LevelError || failure.Tags["stage"] != "control_request" || failure.Tags["operation"] != "revocation_refresh" || failure.Tags["source_file"] != "streak_test.go" {
		t.Fatalf("failure event lost its step or call site: level=%s tags=%v", failure.Level, failure.Tags)
	}
	for range 1000 {
		streak.Fail(t.Context(), "control_request", syscall.ENOSPC)
	}
	if len(transport.events) != 2 || transport.events[1].Tags["cause"] != "resource_exhausted" {
		t.Fatalf("a different failure in the streak was not reported once: %d events", len(transport.events))
	}
	streak.Succeed(t.Context())
	streak.Succeed(t.Context())
	if len(transport.events) != 3 {
		t.Fatalf("recovery sent %d events, want exactly 1", len(transport.events)-2)
	}
	recovery := transport.events[2]
	if recovery.Level != sentry.LevelInfo || recovery.Tags["outcome"] != "recovered" || recovery.Tags["support_reference"] != failure.Tags["support_reference"] || !slices.Equal(recovery.Fingerprint, failure.Fingerprint) {
		t.Fatalf("recovery is not an info event in the failure's group: level=%s tags=%v fingerprint=%v want %v", recovery.Level, recovery.Tags, recovery.Fingerprint, failure.Fingerprint)
	}
}

// Answers the server owns (5xx, 429) and expected network causes are recorded but never an exception: an outage
// across the fleet sends nothing, and its end sends no recovery either.
func TestStreakSendsNothingForServerAnswersAndNetworkCauses(t *testing.T) {
	transport := streakReporter(t)
	var recorded int
	restore := InstallFaultObserver(func(context.Context, Fault) { recorded++ })
	defer restore()
	streak := Streak{Component: "paperboat-daemon", Operation: "machine_events", Code: "control_request_failed"}
	for range 1000 {
		streak.Fail(t.Context(), "delivery", streakAnswer(503))
		streak.Fail(t.Context(), "delivery", streakAnswer(429))
		streak.Fail(t.Context(), "delivery", syscall.ECONNREFUSED)
		streak.Fail(t.Context(), "delivery", context.Canceled)
	}
	streak.Succeed(t.Context())
	if len(transport.events) != 0 {
		t.Fatalf("server answers and network causes sent %d events", len(transport.events))
	}
	if recorded != 4 { // three kinds recorded locally once each, plus the local recovery record
		t.Fatalf("local records = %d, want 4", recorded)
	}
}

// One streak records at most 16 kinds plus one overflow record and raises at most 4 of them, however many different
// failures a loop produces; expected kinds do not use up the exceptions a later defect needs.
func TestStreakBoundsKindsPerStreak(t *testing.T) {
	transport := streakReporter(t)
	var recorded int
	restore := InstallFaultObserver(func(context.Context, Fault) { recorded++ })
	defer restore()
	streak := Streak{Component: "paperboat-daemon", Operation: "tunnel", Code: "service_failed"}
	for range 100 {
		streak.Fail(t.Context(), "control_request", syscall.ECONNREFUSED)
		streak.Fail(t.Context(), "control_request", syscall.ETIMEDOUT)
	}
	stages := []string{"uninstall_prepare", "uninstall_lock", "uninstall_recover", "uninstall_sessions", "uninstall_activator", "uninstall_services", "uninstall_power", "uninstall_journal", "uninstall_files", "uninstall_lock_close", "native_uninstall", "account_sweep", "machine_guard", "machine_guard_stop", "machine_guard_files", "machine_guard_addresses", "machine_guard_proxy", "machine_guard_trust", "machine_guard_firewall", "machine_guard_account"}
	reporter := Current()
	for _, stage := range stages {
		reporter.mu.Lock()
		reporter.explicit = reporting.MinuteCounter{} // the per-minute event allowance is not what this test bounds
		reporter.mu.Unlock()
		for range 100 {
			streak.Fail(t.Context(), stage, errors.New("PRIVATE"))
		}
	}
	if recorded != 16+1 || len(transport.events) != 4 {
		t.Fatalf("recorded %d kinds and raised %d, want 16 and one overflow record, and 4", recorded, len(transport.events))
	}
}
