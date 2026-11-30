package quicend

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/quic-go/quic-go"
)

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		err    error
		reason string
		code   uint64
	}{
		{err: nil},
		{err: io.EOF},
		{err: context.Canceled},
		{err: net.ErrClosed},
		{err: &quic.ApplicationError{Remote: true}},
		{err: &quic.ApplicationError{ErrorCode: 3}},
		{err: &quic.StreamError{}},
		{err: &quic.TransportError{}},
		{err: &quic.ApplicationError{Remote: true, ErrorCode: 2}, reason: "peer_closed_with_error", code: 2},
		{err: &quic.IdleTimeoutError{}, reason: "idle_timeout"},
		{err: &quic.StatelessResetError{}, reason: "stateless_reset"},
		{err: &quic.TransportError{ErrorCode: quic.InternalError}, reason: "transport_error", code: uint64(quic.InternalError)},
		{err: &quic.StreamError{ErrorCode: 9}, reason: "stream_reset", code: 9},
		{err: fmt.Errorf("read: %w", syscall.ECONNRESET), reason: "connection_reset"},
		{err: syscall.EPIPE, reason: "broken_pipe"},
		{err: fmt.Errorf("failed to read frame header: %w", io.EOF), reason: "connection_lost"},
		{err: io.ErrUnexpectedEOF, reason: "connection_lost"},
		{err: os.ErrDeadlineExceeded, reason: "timeout"},
		{err: errors.New("other"), reason: "transport"},
	} {
		failure, failed := Classify(c.err)
		if failed != (c.reason != "") || failure.Reason != c.reason || failure.Code != c.code {
			t.Errorf("Classify(%v) = %+v, %v; want %q %d", c.err, failure, failed, c.reason, c.code)
		}
	}
}
