package native

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/quic-go/quic-go"
)

// refusingConn is a stream the host refused as temporarily unavailable.
type refusingConn struct{ net.Conn }

func (refusingConn) Read([]byte) (int, error) {
	return 0, &quic.StreamError{Remote: true, ErrorCode: AdmissionUnavailable}
}
func (refusingConn) Close() error                    { return nil }
func (refusingConn) SetReadDeadline(time.Time) error { return nil }

// endingSession refuses one admission, then lets end close ctx at the step the test names.
func endingSession(wait func(cancel context.CancelFunc) error, open func(ctx context.Context, cancel context.CancelFunc) error) (context.Context, *Session) {
	ctx, cancel := context.WithCancel(context.Background())
	return ctx, &Session{
		retryWait: func(context.Context, time.Duration) error { return wait(cancel) },
		openAdmission: func(ctx context.Context, _ []byte, _, _ string) (net.Conn, error) {
			return nil, open(ctx, cancel)
		},
	}
}

func TestAdmitNamesRefusalsWhenCanceledBeforeTheNextOpen(t *testing.T) {
	ctx, s := endingSession(func(cancel context.CancelFunc) error { cancel(); return nil },
		func(context.Context, context.CancelFunc) error { t.Fatal("opened after ctx ended"); return nil })
	_, err := s.admit(ctx, refusingConn{}, nil, "r", "terminal", nil)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "host refused 1 time as") {
		t.Fatalf("admit = %v, want the cancel after 1 refusal", err)
	}
}

func TestAdmitNamesRefusalsOnlyWhenTheOpenEndsWithTheContext(t *testing.T) {
	other := errors.New("protocol")
	for name, cause := range map[string]func(ctx context.Context) error{"ctx": context.Cause, "other": func(context.Context) error { return other }} {
		ctx, s := endingSession(func(context.CancelFunc) error { return nil },
			func(ctx context.Context, cancel context.CancelFunc) error { cancel(); return cause(ctx) })
		_, err := s.admit(ctx, refusingConn{}, nil, "r", "terminal", nil)
		if name == "ctx" && (!errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "host refused 1 time as")) {
			t.Fatalf("open ended by ctx = %v, want the cancel after 1 refusal", err)
		}
		if name == "other" && err != other {
			t.Fatalf("open failing for another cause as ctx ends = %v, want it unchanged", err)
		}
	}
}

func TestRefusedUntilCountsInPlainWords(t *testing.T) {
	if got := refusedUntil(context.Canceled, 2).Error(); !strings.Contains(got, "refused 2 times") {
		t.Fatalf("refusedUntil(2) = %q", got)
	}
}

// timedOutConn is a stream whose read timer fired before the context's own timer for the same deadline.
type timedOutConn struct{ net.Conn }

func (timedOutConn) Read([]byte) (int, error)        { return 0, os.ErrDeadlineExceeded }
func (timedOutConn) Close() error                    { return nil }
func (timedOutConn) SetReadDeadline(time.Time) error { return nil }

func TestAdmitReportsContextDeadlineWhenTheStreamTimerFiresFirst(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := (&Session{}).admit(ctx, timedOutConn{}, nil, "r", "terminal", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("admit = %v, want the context deadline, not the stream's timeout", err)
	}
}
