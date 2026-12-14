package errorreport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"

	"github.com/getsentry/sentry-go"
)

// gateCounts is what one report of err as code produced: exceptions, paperboat.operation logs and operation counts.
func gateCounts(t *testing.T, report func(*Reporter)) (exceptions, logs, counts int) {
	t.Helper()
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 1)
	report(r)
	r.Flush(context.Background())
	for _, event := range transport.Events() {
		exceptions += len(event.Exception)
		logs += len(event.Logs)
		for _, metric := range event.Metrics {
			if metric.Name == "paperboat.operation.count" {
				counts++
			}
		}
	}
	return exceptions, logs, counts
}

// The tracker gets panics, our own bugs and setup failures. An expected cause (the network's or a caller's doing)
// is a log line and a counter, whichever code reports it (cloudflared ignoredErrors, Teleport IsOKNetworkError).
func TestExpectedCausesAreLoggedAndCountedNeverExceptions(t *testing.T) {
	for cause, err := range map[string]error{
		"connection_reset":    &net.OpError{Op: "read", Err: syscall.ECONNRESET},
		"broken_pipe":         &net.OpError{Op: "write", Err: syscall.EPIPE},
		"connection_closed":   fmt.Errorf("serve: %w", net.ErrClosed),
		"end_of_stream":       io.EOF,
		"truncated_stream":    io.ErrUnexpectedEOF,
		"network_unreachable": &net.OpError{Op: "dial", Err: syscall.ENETUNREACH},
		"network_timeout":     &net.DNSError{IsTimeout: true},
		"dns_failure":         &net.DNSError{Err: "no such host"},
		"connection_refused":  &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
		"deadline_exceeded":   context.DeadlineExceeded,
		"context_canceled":    context.Canceled,
	} {
		for _, code := range []string{"native_private_failed", "service_failed", "peer_authority_failed"} {
			var fault Fault
			exceptions, logs, counts := gateCounts(t, func(r *Reporter) {
				fault = r.CaptureFailure(context.Background(), "paperboat-daemon", "peer_stream", "stream_open", code, err)
			})
			if fault.Cause != cause || exceptions != 0 || logs != 1 || counts != 1 {
				t.Errorf("%s/%s: cause=%q exceptions=%d logs=%d counts=%d, want 0/1/1", cause, code, fault.Cause, exceptions, logs, counts)
			}
		}
	}
}

func TestInternalPanicAndSetupFailuresStillReachTheTracker(t *testing.T) {
	refused := error(statusFault(401))
	timeout := &net.DNSError{IsTimeout: true}
	for name, test := range map[string]struct {
		report func(*Reporter)
		want   int
	}{
		"internal": {func(r *Reporter) {
			r.CaptureFailure(context.Background(), "paperboat-daemon", "peer_stream", "stream_open", "native_private_failed", errors.New("frame decode"))
		}, 1},
		"panic": {func(r *Reporter) { r.Capture(context.Background(), "paperboat-daemon", "process_panic") }, 1},
		"setup refusal": {func(r *Reporter) {
			r.CaptureSetupFailure(context.Background(), "paperboat-cli", "login", "control_request", "control_request_failed", refused)
		}, 1},
		"setup with expected one": {func(r *Reporter) {
			r.CaptureSetupFailure(context.Background(), "paperboat-cli", "install", "control_request", "control_request_failed", timeout)
		}, 1},
		"refusal outside setup": {func(r *Reporter) {
			r.CaptureFailure(context.Background(), "paperboat-cli", "login", "control_request", "control_request_failed", refused)
		}, 0},
	} {
		if exceptions, _, _ := gateCounts(t, test.report); exceptions != test.want {
			t.Errorf("%s: exceptions=%d, want %d", name, exceptions, test.want)
		}
	}
}

// A component whose start was refused locally and already explained (a revoked identity waiting out its backoff)
// is no failed component start; any other failure still is one.
func TestServiceLifecycleSkipsLocallyExplainedRefusals(t *testing.T) {
	var seen int
	defer InstallFaultObserver(func(context.Context, Fault) { seen++ })()
	r := newSignalReporter("https://public@example.invalid/1", "test", &sentry.MockTransport{}, true, true, 1)
	r.ServiceLifecycle(context.Background(), "storage", "component_start", fmt.Errorf("start: %w", quietRefusal{}))
	if seen != 0 {
		t.Fatalf("a held-back refusal was recorded %d times", seen)
	}
	r.ServiceLifecycle(context.Background(), "storage", "component_start", errors.New("boom"))
	if seen != 1 {
		t.Fatalf("an ordinary start failure was recorded %d times", seen)
	}
}
