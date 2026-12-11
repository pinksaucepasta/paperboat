package sessionowner

import (
	"encoding/json"
	"os"
	"path/filepath"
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
	if err := os.WriteFile(filepath.Join(root, d.Generation+".json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
}
