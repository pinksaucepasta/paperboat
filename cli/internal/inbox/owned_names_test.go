package inbox

import "testing"

func TestOwnedFileNameCoversTheInboxsOwnFiles(t *testing.T) {
	for name, want := range map[string]bool{
		".paperboat-receipts.json":                    true,
		".paperboat-receipts.lock":                    true,
		".paperboat-transfer-abc.part":                true,
		".paperboat-inbox-probe-123":                  true,
		".paperboat-receipts.json5577006791947779410": true, // atomicfile temporary (Unix)
		".paperboat-0123456789abcdef0123456789abcdef": true, // atomicfile temporary (Windows)
		"report.pdf":                   false,
		".paperboat-receipts.json.bak": false,
	} {
		if got := OwnedFileName(name); got != want {
			t.Fatalf("%q: %v, want %v", name, got, want)
		}
	}
}
