package filetransfer

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// TestTransferIDMatchesMinter pins protocol.ValidFileTransferID (what a receiver accepts) to the IDs this
// service mints.
func TestTransferIDMatchesMinter(t *testing.T) {
	service, _, _ := newService(t)
	for range 64 {
		id, err := service.newID()
		if err != nil {
			t.Fatal(err)
		}
		if !protocol.ValidFileTransferID(id) {
			t.Fatalf("minted transfer ID %q is not accepted by protocol.ValidFileTransferID", id)
		}
	}
}
