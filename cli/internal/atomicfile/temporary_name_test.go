package atomicfile

import "testing"

func TestIsTemporaryForMatchesWritesOwnTemporaries(t *testing.T) {
	for file, want := range map[string]bool{
		".receipts.json8812345":                       true,
		".paperboat-0123456789abcdef0123456789abcdef": true,
		".receipts.json":                              false,
		".receipts.jsonx1":                            false,
		".paperboat-0123":                             false,
		"receipts.json123":                            false,
	} {
		if got := IsTemporaryFor("receipts.json", file); got != want {
			t.Fatalf("%q: %v, want %v", file, got, want)
		}
	}
}
