package inbox

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

func TestOwnedFileNameCoversTheInboxsOwnFiles(t *testing.T) {
	for name, want := range map[string]bool{
		".paperboat-receipts.json": true,
		".paperboat-receipts.lock": true,
		".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part":     true,
		".paperboat-transfer-self_0123456789abcdef.part":                             true,
		".paperboat-transfer-x.part":                                                 false,
		".paperboat-transfer-abc.part":                                               false,
		".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part.bak": false,
		".paperboat-inbox-probe-123":                                                 true,
		"..paperboat-receipts.json5577006791947779410":                                true, // atomicfile temporary (Unix)
		".paperboat-0123456789abcdef0123456789abcdef":                                true, // atomicfile temporary (Windows)
		"report.pdf":                   false,
		".paperboat-receipts.json.bak": false,
	} {
		if got := OwnedFileName(name); got != want {
			t.Fatalf("%q: %v, want %v", name, got, want)
		}
	}
}

// A manifest whose transfer ID is not a minted format is refused before any file is named after it.
func TestDeliverRefusesUnrecognizedTransferID(t *testing.T) {
	inbox := &Inbox{}
	for _, id := range []string{"x", "ft_resume", "../escape", "transfer_0F8E2C1A-9B3D-4E5F-A617-28394A5B6C7D"} {
		err := inbox.validateManifest(filetransfer.Manifest{TransferID: id})
		if !errors.Is(err, errUnrecognizedTransferID) || errorCode(err) != "invalid_path" {
			t.Fatalf("validateManifest(%q) = %v (code %q), want the unrecognized-transfer-ID refusal", id, err, errorCode(err))
		}
	}
}
