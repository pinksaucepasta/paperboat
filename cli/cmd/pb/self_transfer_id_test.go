package main

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

func TestSelfTransferIDMatchesProtocol(t *testing.T) {
	for _, name := range []string{"report.pdf", "a", "Ünïcode name.txt"} {
		if id := selfTransferID(name); !protocol.ValidFileTransferID(id) {
			t.Fatalf("selfTransferID(%q) = %q is not accepted by protocol.ValidFileTransferID", name, id)
		}
	}
}
