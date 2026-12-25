package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
)

func TestSelfTransferIDMatchesProtocol(t *testing.T) {
	for _, name := range []string{"report.pdf", "a", "Ünïcode name.txt"} {
		if id := selfTransferID(inboxtest.FileID(name)); !protocol.ValidFileTransferID(id) {
			t.Fatalf("the id of %q, %q, is not accepted by protocol.ValidFileTransferID", name, id)
		}
	}
}
