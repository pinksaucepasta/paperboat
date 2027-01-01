package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox/inboxtest"
)

// This computer's Inbox names who sent a file; other lists have no such column.
func TestTransfersNameTheSenderWhereItIsKnown(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "report.pdf")
	if err := os.WriteFile(path, []byte("report"), 0o600); err != nil {
		t.Fatal(err)
	}
	list := func() string {
		page, err := thisComputerTransfers{root: root, machineID: "machine_1"}.ListPage(t.Context(), "", 50, 0, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		writeTransfers(&out, page.Items)
		return out.String()
	}
	if got := list(); strings.Contains(got, "FROM") {
		t.Fatalf("nobody is known: %s", got)
	}
	if err := inbox.NoteSender(path, inbox.Sender{Name: "Ana", Machine: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if got := list(); !strings.Contains(got, "\tFROM\n") || !strings.HasSuffix(got, "\tmachine_1\tAna on laptop\n") {
		t.Fatalf("list = %s", got)
	}
}

func TestSelfTransferIDMatchesProtocol(t *testing.T) {
	for _, name := range []string{"report.pdf", "a", "Ünïcode name.txt"} {
		if id := selfTransferID(inboxtest.FileID(name)); !protocol.ValidFileTransferID(id) {
			t.Fatalf("the id of %q, %q, is not accepted by protocol.ValidFileTransferID", name, id)
		}
	}
}
