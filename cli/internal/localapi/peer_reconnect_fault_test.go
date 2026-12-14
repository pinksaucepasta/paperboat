package localapi

import (
	"errors"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
	"github.com/quic-go/quic-go"
)

// GO-6M: a target that closed its connection (restart/update) is reconnected by the CLI; it is not a stream fault.
func TestPeerReconnectRequiredIsNotReported(t *testing.T) {
	lost := fmt.Errorf("attach helper terminal session: %w", &native.ReconnectRequiredError{PeerID: "machine_1", Err: net.ErrClosed})
	if !peerReconnectRequired(lost) {
		t.Fatal("a peer that closed its connection must be treated as a reconnect, not reported")
	}
	if peerReconnectRequired(errors.New("tls: handshake failure")) {
		t.Fatal("a genuine stream-open failure must still be reported")
	}
}

// A stream the peer closed or reset the ordinary way is counted, not reported; a refused one is a fault.
func TestPeerStreamOpenEndedOrderlyIsNotAFault(t *testing.T) {
	uncertain := fmt.Errorf("exec start: %w", errors.Join(&quic.StreamError{ErrorCode: native.StreamAborted}, native.ErrInputEOFUnsupported))
	if !normalPeerStreamTermination(uncertain) {
		t.Fatal("an orderly reset was reported as a stream-open fault")
	}
	if normalPeerStreamTermination(errors.Join(&quic.StreamError{ErrorCode: native.AdmissionDenied}, io.EOF)) {
		t.Fatal("a refused stream was hidden")
	}
}
