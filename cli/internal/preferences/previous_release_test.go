package preferences

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A file with a value this pb does not know (the tunnel list columns an earlier build wrote) names it and keeps the rest.
func TestLoadKeepsWhatItKnowsOfPreferencesWithAnUnknownValue(t *testing.T) {
	raw, err := os.ReadFile("testdata/2026.11.16.2-preferences.json")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pb.preferences.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	doc, err := Load(path)
	var invalid *InvalidError
	if !errors.As(err, &invalid) || !strings.Contains(invalid.Unwrap().Error(), `"tunnels"`) {
		t.Fatalf("the unknown value was not named: %v", err)
	}
	if doc.Version != 1 || doc.TUI.Keys["tunnel_open"] != "o" || len(doc.TUI.TunnelPanels) != 4 || len(doc.TUI.Columns) != 2 || Validate(doc) != nil {
		t.Fatalf("usable preferences = %+v", doc)
	}
}
