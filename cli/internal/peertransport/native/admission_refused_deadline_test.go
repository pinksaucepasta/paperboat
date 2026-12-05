package native

import (
	"context"
	"errors"
	"net"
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

func TestAdmitNamesRefusalsWhenTheDeadlineEndsBeforeTheNextOpen(t *testing.T) {
	expired, expire := context.WithCancel(context.Background())
	defer expire()
	saved := retryWait
	t.Cleanup(func() { retryWait = saved })
	// The retry pause ends just as the deadline passes: the next loop sees ctx over before opening.
	retryWait = func(context.Context, time.Duration) error { expire(); return nil }
	_, err := (&Session{}).admit(expired, refusingConn{}, nil, "r", "terminal", nil)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "host refused 1 times") {
		t.Fatalf("admit = %v, want the end of ctx after 1 refusal", err)
	}
}

func TestAdmitNamesExpiredOpenOnlyForTheContextsOwnError(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	if err := expiredAfter(ctx, ctx.Err(), 2); !errors.Is(err, context.DeadlineExceeded) ||
		!strings.Contains(err.Error(), "host refused 2 times") {
		t.Fatalf("open ended by ctx = %v, want the deadline after 2 refusals", err)
	}
	other := errors.New("protocol")
	if err := expiredAfter(ctx, other, 2); err != other {
		t.Fatalf("open failing for another cause at expiry = %v, want it unchanged", err)
	}
}
