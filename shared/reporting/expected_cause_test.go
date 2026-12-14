package reporting

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
)

func exceptionsFor(t *testing.T, definition string, err error) (events int, fault Fault) {
	t.Helper()
	transport := &recordingTransport{}
	reporter, err2 := NewTestReporter("paperboat-relay", transport)
	if err2 != nil {
		t.Fatal(err2)
	}
	fault = reporter.CaptureFailure(WithSupportReference(context.Background(), "support_01234567-89ab-4def-8123-456789abcdef"), definition, err)
	reporter.Close()
	return len(transport.events), fault
}

// An expected cause (the network's or a caller's doing) is logged and counted, never an exception; a bug of ours, a
// panic and a startup failure are.
func TestExpectedCausesAreNotExceptions(t *testing.T) {
	for name, err := range map[string]error{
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
	} {
		events, fault := exceptionsFor(t, "service_run", err)
		if fault.Cause != name || events != 0 {
			t.Errorf("%s: cause=%q exceptions=%d, want logged only", name, fault.Cause, events)
		}
	}
	if events, fault := exceptionsFor(t, "service_run", errors.New("frame decode")); fault.Cause != "internal" || events != 1 {
		t.Errorf("internal failure: cause=%q exceptions=%d, want 1", fault.Cause, events)
	}
	// A failure of ours beside a reset is not the network's doing.
	joined := errors.Join(errors.New("frame decode"), &net.OpError{Op: "read", Err: syscall.ECONNRESET})
	if events, _ := exceptionsFor(t, "service_run", joined); events != 1 {
		t.Errorf("bug joined with a reset: exceptions=%d, want 1", events)
	}
	if events, _ := exceptionsFor(t, "process_panic", PanicFailure{}); events != 1 {
		t.Errorf("panic: exceptions=%d, want 1", events)
	}
	if events, fault := exceptionsFor(t, "service_start", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}); fault.Cause != "connection_refused" || events != 1 {
		t.Errorf("startup failure: cause=%q exceptions=%d, want 1", fault.Cause, events)
	}
}

func TestExpectedCauseVocabulary(t *testing.T) {
	for _, cause := range []string{"internal", "process_panic", "permission_denied", "system_error", "not_found", "rate_limited", "service_unavailable"} {
		if ExpectedCause(cause) {
			t.Errorf("%q is a defect or needs its own decision, not an expected cause", cause)
		}
	}
}
