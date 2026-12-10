package localapi

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

// Stream paths dial through the constructor's checked dial, not a bare dial of the socket path: an owner-checked
// client (NewOwnerClient, NewClientServedBy) must never reach a server it did not check.
func TestStreamsUseTheConstructorsDial(t *testing.T) {
	refused := errors.New("server not checked")
	calls := 0
	client := newClientWithDial("unused", time.Second, func(context.Context) (net.Conn, error) {
		calls++
		return nil, refused
	})
	if _, err := client.OpenFileTransferStream(context.Background(), "handle_1"); err == nil || calls != 1 {
		t.Fatalf("file transfer stream err=%v checked dials=%d", err, calls)
	}
}
