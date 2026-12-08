package localapi

import (
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/native"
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
