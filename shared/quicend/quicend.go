// Package quicend names why a QUIC connection or stream ended, in a finite vocabulary that is safe to log.
package quicend

import (
	"errors"

	"github.com/quic-go/quic-go"
)

// Cause classifies the error that ended a connection (context.Cause of its context). "" for nil.
func Cause(err error) string {
	var idle *quic.IdleTimeoutError
	var handshake *quic.HandshakeTimeoutError
	var reset *quic.StatelessResetError
	var application *quic.ApplicationError
	var transport *quic.TransportError
	var stream *quic.StreamError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &idle):
		return "idle_timeout" // no packet from the peer for the whole idle timeout: the path or the peer is gone
	case errors.As(err, &handshake):
		return "handshake_timeout"
	case errors.As(err, &reset):
		return "stateless_reset" // the peer no longer knows this connection: it restarted
	case errors.As(err, &application):
		if application.Remote {
			return "closed_by_peer"
		}
		return "closed_locally"
	case errors.As(err, &stream):
		return side(stream.Remote)
	case errors.As(err, &transport):
		if transport.Remote {
			return "transport_error_from_peer"
		}
		return "transport_error"
	}
	return "other"
}
