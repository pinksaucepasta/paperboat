package localdaemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

// G-47: a stream open the watchdog stopped was only observed, never captured, so a stalled ssh to itself after a
// restart left nothing in Sentry. It is reported exactly once, naming the dial step it waited in and its cause.
func TestStalledStreamOpenIsReportedOnceWithItsStep(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	lifetime := diagnostics.WithReconnect(t.Context(), "attempt1", "target", "connection1")
	diagnostics.ReconnectStep(lifetime, "admission_ack")
	cause := fmt.Errorf("%w after the host refused 97 times as temporarily unavailable", context.Canceled) // the abort

	err := reportStreamOpenFailure(t.Context(), lifetime, peerStreamOpenTimeoutError{cause: cause})
	if len(faults) != 1 || faults[0].Code != "transport_failed" || faults[0].Cause != "deadline_exceeded" || faults[0].Outcome == "canceled" || !errors.Is(err, cause) {
		t.Fatalf("faults=%+v err=%v", faults, err)
	}
	if message := err.Error(); !strings.Contains(message, "waiting in admission_ack") || !strings.Contains(message, "host refused 97 times") {
		t.Fatalf("the report does not name the step and the refusals: %s", message)
	}
	faults = nil
	_ = reportStreamOpenFailure(t.Context(), lifetime, errors.New("refused"))
	if len(faults) != 1 || faults[0].Code != "transport_failed" {
		t.Fatalf("a plain failed open is one observed attempt: %+v", faults)
	}
}

// On a 30% loss link a terminal stream open hung ~110 s (ltc-j1). It is now aborted after the
// per-attempt bound and reported as a retryable transport failure, so pb connect dials again.
func TestNonTerminalStreamOpenIsBoundedAndRetryable(t *testing.T) {
	ctx, abort := context.WithCancel(context.Background())
	started := time.Now()
	_, err := dialWithin(20*time.Millisecond, "ssh", abort, func() (tunnel.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	var retryable interface{ TransportRetryable() bool }
	if !errors.As(err, &retryable) || !retryable.TransportRetryable() || !errors.Is(err, context.Canceled) || time.Since(started) > 5*time.Second {
		t.Fatalf("err=%v after %s", err, time.Since(started))
	}
	if _, err := dialWithin(time.Minute, "ssh", func() { t.Fatal("aborted a quick dial") }, func() (tunnel.Conn, error) { return nil, errors.New("refused") }); err == nil || errors.As(err, &retryable) {
		t.Fatalf("quick failure changed: %v", err)
	}
	execCtx, execAbort := context.WithCancel(context.Background())
	_, err = dialWithin(20*time.Millisecond, "exec", execAbort, func() (tunnel.Conn, error) { <-execCtx.Done(); return nil, execCtx.Err() })
	var coded interface{ LocalAPICode() string }
	if !errors.As(err, &coded) || coded.LocalAPICode() != "exec_start_uncertain" {
		t.Fatalf("a timed-out exec open must be start-uncertain: %v", err)
	}
	// Timed out before the start request was sent (no meow ack): nothing started, a plain transport failure.
	execCtx, execAbort = context.WithCancel(context.Background())
	_, err = dialWithin(20*time.Millisecond, "exec", execAbort, func() (tunnel.Conn, error) {
		<-execCtx.Done()
		return nil, &tunnel.ExecNotStartedError{Cause: execCtx.Err()}
	})
	if errors.As(err, &coded) && coded.LocalAPICode() != "" || !errors.As(err, &retryable) || !retryable.TransportRetryable() {
		t.Fatalf("an exec open that never sent its request must be a retryable transport failure, not uncertain: %v", err)
	}
}

// Terminal setup already has the staged credential/caller deadline and native
// one-second handshake retries. A second watchdog must not cut that loop off.
func TestTerminalSetupPreservesTheRealDialOutcome(t *testing.T) {
	ctx, abort := context.WithCancel(t.Context())
	defer abort()
	realFailure := errors.New("native rejected")
	_, err := dialWithin(20*time.Millisecond, "terminal", abort, func() (tunnel.Conn, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
			return nil, realFailure
		}
	})
	if err != realFailure {
		t.Fatalf("watchdog replaced real dial outcome: %v", err)
	}
}
