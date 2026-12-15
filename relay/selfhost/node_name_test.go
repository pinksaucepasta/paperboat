package selfhost

import (
	"os"
	"path/filepath"
	"testing"
)

// A managed global node's name is its server name's first label; a self-hosted node or an address has none.
func TestNodeNameIsTheGlobalServerNamesFirstLabel(t *testing.T) {
	for _, c := range []struct{ state, want string }{
		{`{"version":1,"config":{"endpoint_host":"europe-helsinki-1.example.test"},"claim":{"scope_type":"global"}}`, "europe-helsinki-1"},
		{`{"version":1,"config":{"endpoint_host":"relay.example.test"},"claim":{"scope_type":"customer"}}`, ""},
		{`{"version":1,"config":{"endpoint_host":"192.0.2.10"},"claim":{"scope_type":"global"}}`, ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "selfhost.json"), []byte(c.state), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := NodeName(dir); got != c.want {
			t.Fatalf("%s: NodeName %q, want %q", c.state, got, c.want)
		}
	}
	if got := NodeName(t.TempDir()); got != "" {
		t.Fatalf("no installation: %q", got)
	}
}
