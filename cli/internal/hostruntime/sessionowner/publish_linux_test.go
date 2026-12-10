package sessionowner

import (
	"encoding/json"
	"os"
	"testing"
)

// publishForTest writes d into the catalog at root with its capability, as a sessions child publishes itself.
func publishForTest(t testing.TB, root string, d Descriptor) {
	t.Helper()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := prepareCatalogCapability(d); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	path, err := Find(root, d.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}
