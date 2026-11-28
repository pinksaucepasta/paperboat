package quicend

import (
	"errors"
	"fmt"
	"testing"

	"github.com/quic-go/quic-go"
)

func TestCause(t *testing.T) {
	for want, err := range map[string]error{
		"":                          nil,
		"idle_timeout":              fmt.Errorf("wrapped: %w", &quic.IdleTimeoutError{}),
		"handshake_timeout":         &quic.HandshakeTimeoutError{},
		"stateless_reset":           &quic.StatelessResetError{},
		"closed_by_peer":            &quic.ApplicationError{Remote: true},
		"closed_locally":            &quic.ApplicationError{},
		"transport_error":           &quic.TransportError{},
		"transport_error_from_peer": &quic.TransportError{Remote: true},
		"other":                     errors.New("secret detail that must not be logged"),
	} {
		if got := Cause(err); got != want {
			t.Errorf("Cause(%v) = %q, want %q", err, got, want)
		}
	}
}
