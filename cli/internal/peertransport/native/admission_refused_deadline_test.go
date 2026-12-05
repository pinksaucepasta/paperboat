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
type refusingConn struct {
	net.Conn
	closed *bool
}

func (c refusingConn) Read([]byte) (int, error) {
	return 0, &quic.StreamError{Remote: true, ErrorCode: AdmissionUnavailable}
}
func (c refusingConn) Close() error                    { *c.closed = true; return nil }
func (c refusingConn) SetReadDeadline(time.Time) error { return nil }

// expiringContext ends between the retry wait and the next open: the first Err after the refused stream closed
// still sees time left, the next one sees the deadline.
type expiringContext struct {
	context.Context
	closed *bool
	seen   bool
}

func (c *expiringContext) Err() error {
	if !*c.closed {
		return nil
	}
	if c.seen {
		return context.DeadlineExceeded
	}
	c.seen = true
	return nil
}

func TestAdmitNamesRefusalsWhenTheDeadlineEndsBeforeTheNextOpen(t *testing.T) {
	closed := false
	ctx := &expiringContext{Context: context.Background(), closed: &closed}
	_, err := (&Session{}).admit(ctx, refusingConn{closed: &closed}, nil, "r", "terminal", nil)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "host refused 1 times") {
		t.Fatalf("admit = %v, want the deadline after 1 refusal", err)
	}
}
