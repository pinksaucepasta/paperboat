package native

import (
	"context"
	"errors"

	"github.com/quic-go/quic-go"
)

// ReconnectRequiredError reports that an established peer QUIC connection was
// irreversibly lost. The application session manager owns obtaining fresh
// admission and resuming the application protocol; native transport never
// retries or replays a stream itself.
type ReconnectRequiredError struct {
	PeerID string
	Err    error
}

func (e *ReconnectRequiredError) Error() string {
	return "peer connection lost; reconnect required"
}

func (e *ReconnectRequiredError) Unwrap() error { return e.Err }

// ReconnectRequired marks a peer that closed or lost its connection (restart, update): the session manager reconnects,
// so reporters treat it as expected rather than a fault.
func (e *ReconnectRequiredError) ReconnectRequired() bool { return e != nil }

func reconnectRequired(peerID string, err error, locallyClosing bool) error {
	if err == nil || locallyClosing || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var streamErr *quic.StreamError
	if errors.As(err, &streamErr) {
		return err
	}
	var idleErr *quic.IdleTimeoutError
	var resetErr *quic.StatelessResetError
	if errors.As(err, &idleErr) || errors.As(err, &resetErr) || errors.Is(err, quic.ErrTransportClosed) {
		return &ReconnectRequiredError{PeerID: peerID, Err: err}
	}
	var applicationErr *quic.ApplicationError
	if errors.As(err, &applicationErr) && applicationErr.Remote && applicationErr.ErrorCode == 0 {
		return &ReconnectRequiredError{PeerID: peerID, Err: err}
	}
	// Transport errors include protocol and TLS/crypto violations. They are
	// deliberately terminal so a caller cannot turn them into a retry loop.
	return err
}
