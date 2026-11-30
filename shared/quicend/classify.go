package quicend

import (
	"context"
	"errors"
	"io"
	"net"
	"syscall"

	"github.com/quic-go/quic-go"
)

// Failure is a failed end. Reason is a fixed code; Code is the close code the other side sent, when it sent one.
type Failure struct {
	Reason string
	Code   uint64
}

// Classify reports whether err is a failed end. A close announced with code zero, the end of a stream, and this
// process's own close or cancellation are normal ends.
func Classify(err error) (Failure, bool) {
	var (
		application *quic.ApplicationError
		idle        *quic.IdleTimeoutError
		reset       *quic.StatelessResetError
		transport   *quic.TransportError
		stream      *quic.StreamError
		timeout     net.Error
	)
	named := func(reason string) (Failure, bool) { return Failure{Reason: reason}, true }
	normal := func() (Failure, bool) { return Failure{}, false }
	switch {
	case err == nil || err == io.EOF:
		return normal()
	// quic-go's errors also match net.ErrClosed, so they are told apart first.
	case errors.As(err, &application):
		if !application.Remote || application.ErrorCode == 0 {
			return normal()
		}
		return Failure{Reason: "peer_closed_with_error", Code: uint64(application.ErrorCode)}, true
	case errors.As(err, &idle):
		return named("idle_timeout")
	case errors.As(err, &reset):
		return named("stateless_reset")
	case errors.As(err, &transport):
		if transport.ErrorCode == quic.NoError {
			return normal()
		}
		return Failure{Reason: "transport_error", Code: uint64(transport.ErrorCode)}, true
	case errors.As(err, &stream):
		if stream.ErrorCode == 0 {
			return normal()
		}
		return Failure{Reason: "stream_reset", Code: uint64(stream.ErrorCode)}, true
	case errors.Is(err, context.Canceled) || errors.Is(err, net.ErrClosed):
		return normal()
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
		return named("timeout")
	case errors.Is(err, syscall.ECONNRESET):
		return named("connection_reset")
	case errors.Is(err, syscall.EPIPE):
		return named("broken_pipe")
	// A bare io.EOF above is an orderly end; a wrapped or unexpected one is a connection that vanished.
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF):
		return named("connection_lost")
	default:
		return named("transport")
	}
}
