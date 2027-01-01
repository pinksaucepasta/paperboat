package inbox

import (
	"errors"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/filetransfer"
)

func TestOwnedFileNameCoversTheInboxsOwnFiles(t *testing.T) {
	for name, want := range map[string]bool{
		".paperboat-receipts.json": true,
		".paperboat-receipts.lock": true,
		".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part":     true,
		".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.lock":     true,
		".paperboat-transfer-self_0123456789abcdef.lock.part":                        false,
		".paperboat-transfer-self_0123456789abcdef.part":                             true,
		".paperboat-transfer-x.part":                                                 false,
		".paperboat-transfer-abc.part":                                               false,
		".paperboat-transfer-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.part.bak": false,
		".paperboat-inbox-probe-123":                                                 true,
		"..paperboat-receipts.json5577006791947779410":                               true, // atomicfile temporary (Unix)
		".paperboat-links.json":                                                      true,
		".paperboat-links.lock":                                                      true,
		"..paperboat-links.json5577006791947779410":                                  true,
		".paperboat-senders.json":                                                    true,
		"..paperboat-senders.json5577006791947779410":                                true,
		".paperboat-senders.json.bak":                                                false,
		".paperboat-ids.key":                                                         true,
		".paperboat-ids.key.bak":                                                     false,
		".paperboat-links.json.bak":                                                  false,
		".paperboat-0123456789abcdef0123456789abcdef":                                true, // atomicfile temporary (Windows)
		"report.pdf":                   false,
		".paperboat-receipts.json.bak": false,
		".paperboat-unpack-transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d": true,
		".transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.publish":          true,
		".self_0123456789abcdef.publish":                                  true,
		".notes.publish":                                                  false,
		"transfer_0f8e2c1a-9b3d-4e5f-a617-28394a5b6c7d.publish":           false,
		".pb-folder-0123456789abcdef":                                     true,
		".pb-folder-notes":                                                false,
		".paperboat-saved.json":                                           true,
		".paperboat-saved.json.new":                                       true,
		".paperboat-saved.json.bak":                                       true,
		".paperboat-saved-0123456789abcdef.json":                          true,
		".paperboat-saved-0123456789abcdef.json.new":                      true,
		".paperboat-saved-notes.json":                                     false,
		".paperboat-saved-0123456789ABCDEf.json.old":                      false,
		".paperboat-saved":                                                false,
		".env":                                                            false,
		".paperboat":                                                      false,
		".paperboat-receipts (2).json":                                    false,
	} {
		if got := OwnedFileName(name); got != want {
			t.Fatalf("%q: %v, want %v", name, got, want)
		}
	}
	// Another case of a name is that name where the file system says so.
	folds := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	for _, name := range []string{".Paperboat-Receipts.JSON", ".PAPERBOAT-LINKS.LOCK", ".paperboat-link\u017f.json"} {
		if got := OwnedFileName(name); got != folds {
			t.Fatalf("%q: %v, want %v", name, got, folds)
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
