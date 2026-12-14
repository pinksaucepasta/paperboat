package errorreport

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"

	"github.com/getsentry/sentry-go"
)

// reportThroughReporter sends one failure through a real Reporter (logs, metrics and exceptions on) and returns
// how many exception events and observed logs reached the fake transport, the failure tally and the local record.
func reportThroughReporter(t *testing.T, component, operation, stage, code string, err error) (exceptions, logs int, tally uint64, local []Fault) {
	t.Helper()
	restore := InstallFaultObserver(func(_ context.Context, f Fault) { local = append(local, f) })
	defer restore()
	transport := &sentry.MockTransport{}
	r := newSignalReporter("https://public@example.invalid/1", "test", transport, true, true, 0)
	r.CaptureFailure(context.Background(), component, operation, stage, code, err)
	r.failures.mu.Lock() // before Flush: the final flush uploads and clears the tally
	for _, n := range r.failures.counts {
		tally += n
	}
	r.failures.mu.Unlock()
	r.Flush(context.Background())
	for _, event := range transport.Events() {
		if len(event.Exception) > 0 {
			exceptions++
		}
		logs += len(event.Logs)
	}
	return
}

func TestPeerResetsAreObservedNotExceptions(t *testing.T) {
	reset := &net.OpError{Op: "read", Err: syscall.ECONNRESET}
	pipe := &net.OpError{Op: "write", Err: syscall.EPIPE}
	for _, test := range []struct {
		name                          string
		operation, stage, code, cause string
		err                           error
		exceptions                    int
	}{
		{"private access reset", "local_gateway", "delivery", PrivateAccessCode("copy", reset), "connection_reset", reset, 0},
		{"private access broken pipe", "connect", "peer_connect", PrivateAccessCode("dial", pipe), "broken_pipe", pipe, 0},
		{"peer stream reset", "peer_stream", "delivery", "terminal_session_failed", "connection_reset", reset, 0},
		{"native private accept reset", "connect", "peer_connect", "native_private_failed", "broken_pipe", pipe, 0},
		// Whatever the code, a network cause alone is observed; a cause of ours (internal) and a bug joined with one are not.
		{"private access timeout", "local_gateway", "delivery", "private_access_copy_failed", "network_timeout", syscall.ETIMEDOUT, 0},
		{"peer stream internal", "peer_stream", "delivery", "terminal_session_failed", "internal", errors.New("boom"), 1},
		{"control request reset", "control_request", "control_request", "control_request_failed", "connection_reset", reset, 0},
		// Our own failure joined with a reset is not the network's doing: still an exception.
		{"framing bug joined with a reset", "local_gateway", "delivery", "private_access_reset", "connection_reset", errors.Join(errors.New("frame decode"), reset), 1},
		{"reset joined with an orderly close", "local_gateway", "delivery", "private_access_reset", "connection_closed", errors.Join(net.ErrClosed, reset), 0},
		{"peer refusal carrying a reset", "connect", "listener_accept", "private_access_peer_lookup_failed", "connection_reset", reset, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			exceptions, logs, tally, local := reportThroughReporter(t, "pb", test.operation, test.stage, test.code, test.err)
			if exceptions != test.exceptions {
				t.Fatalf("exception events = %d, want %d", exceptions, test.exceptions)
			}
			if logs != 1 || tally != 1 || len(local) != 1 || local[0].Cause != test.cause {
				t.Fatalf("observed evidence lost: logs=%d tally=%d local=%+v", logs, tally, local)
			}
		})
	}
}

func TestObservedOnlyPeerResetScope(t *testing.T) {
	for _, test := range []struct {
		f    Fault
		want bool
	}{
		{Fault{PeerResetOnly: true, Code: "private_access_reset"}, true},
		{Fault{PeerResetOnly: true, Operation: "peer_stream", Code: "service_failed"}, true},
		{Fault{PeerResetOnly: true, Code: "control_request_failed", Operation: "control_request"}, false},
		{Fault{Code: "private_access_reset"}, false},
	} {
		if got := ObservedOnlyPeerReset(test.f); got != test.want {
			t.Errorf("ObservedOnlyPeerReset(%+v) = %v, want %v", test.f, got, test.want)
		}
	}
}
