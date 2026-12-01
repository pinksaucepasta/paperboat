package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// G-33: pb uninstall listed the cache's client-caps file as "left in place" and kept ~/Library/Caches/paperboat.
// The cache is Paperboat's own: every file it writes there is owned and removed.
func TestUninstallOwnsTheClientCapsCache(t *testing.T) {
	root := filepath.Join(t.TempDir(), "paperboat")
	digest := strings.Repeat("ab", 32)
	for _, name := range []string{digest + ".json", digest + "-client-caps.json"} {
		path := filepath.Join(root, "update-policy", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if foreign := foreignUserPaths([]string{root}, nil); len(foreign) != 0 {
		t.Fatalf("cache files reported as not Paperboat's: %v", foreign)
	}
}
