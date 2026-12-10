//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Restored from main (purge_unix_test.go): uninstall removes exactly pb's own manual pages; another program's page
// and a link to one of pb's pages stay, also in a manual section anyone can write.
func TestDarwinPurgeSharedManualLifetime(t *testing.T) {
	for _, man1Mode := range []os.FileMode{0o755, 0o777} {
		t.Run(man1Mode.String(), func(t *testing.T) {
			h, _ := darwinHostWithManuals(t)
			section := filepath.Join(h.manDir, "man1")
			pages := manualPages(t, h.manDir)
			foreign, link := filepath.Join(section, "pb-foreign.1"), filepath.Join(section, "pb-link.1")
			// >= 32 bytes, so the page reaches the ownership-marker comparison in removeOwned: a shorter page
			// is skipped on the short read alone and would not notice the marker check being dropped (M7).
			foreignPage := "foreign manual from another program\n"
			if err := os.WriteFile(foreign, []byte(foreignPage), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(pages[0], link); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(section, man1Mode); err != nil {
				t.Fatal(err)
			}
			if err := h.uninstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, page := range pages {
				if _, err := os.Lstat(page); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("uninstall kept %s: %v", filepath.Base(page), err)
				}
			}
			if data, err := os.ReadFile(foreign); err != nil || string(data) != foreignPage {
				t.Fatalf("another program's page was changed: %q %v", data, err)
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("a link in the manual section was removed or replaced: %v", err)
			}
		})
	}
}
