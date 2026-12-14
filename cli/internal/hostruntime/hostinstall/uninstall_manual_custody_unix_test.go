//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	documentation "github.com/pinksaucepasta/paperboat/cli/docs"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main (purge_unix_test.go): pb's own manual pages are removed however the manual tree is moded (Intel
// Homebrew: /usr/local/share is user:admin, mode 775), and the user's data is removed either way: a manual tree pb
// cannot clean is a warning, never a failed uninstall.
func TestDarwinPurgeSharedManualCustodyNeverBlocksTheUsersData(t *testing.T) {
	for name, tc := range map[string]struct{ shareMode, man1Mode os.FileMode }{
		"group-writable parent":         {0o775, 0o755},
		"group-writable man1":           {0o755, 0o775},
		"world-writable man1":           {0o755, 0o777},
		"group-writable share and man1": {0o775, 0o775},
	} {
		t.Run(name, func(t *testing.T) {
			h, share := darwinHostWithManuals(t)
			for path, mode := range map[string]os.FileMode{share: tc.shareMode, h.manDir: 0o755, filepath.Join(h.manDir, "man1"): tc.man1Mode} {
				if err := os.Chmod(path, mode); err != nil {
					t.Fatal(err)
				}
			}
			pages := manualPages(t, h.manDir)
			if err := h.uninstall(context.Background()); err != nil {
				t.Fatalf("uninstall failed because of the shared manuals: %v", err)
			}
			for _, page := range pages {
				if _, err := os.Lstat(page); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the manual %s was kept: %v", filepath.Base(page), err)
				}
			}
			assertUserDataGone(t, h)
		})
	}
	t.Run("a manual section pb cannot clean", func(t *testing.T) {
		h, _ := darwinHostWithManuals(t)
		section := filepath.Join(h.manDir, "man1")
		elsewhere := t.TempDir()
		if err := os.RemoveAll(section); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, section); err != nil {
			t.Fatal(err)
		}
		// Warning only (old purge_unix.go removeUnneededSharedManuals): failing would repeat on every retry.
		if err := h.uninstall(context.Background()); err != nil {
			t.Fatalf("a manual section pb cannot clean failed the uninstall: %v", err)
		}
		if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
			t.Fatalf("the uninstall followed the manual link: %v %v", entries, err)
		}
		assertUserDataGone(t, h)
	})
}

// darwinHostWithManuals is an installed darwin host whose manuals are in a man tree of their own; it returns the
// tree's share directory.
func darwinHostWithManuals(t *testing.T) (unixHost, string) {
	t.Helper()
	h, _ := testHost(t, "darwin")
	h.unitPath = filepath.Join(filepath.Dir(h.unitPath), "com.pinksaucepasta.paperboatd.plist")
	installed(t, h)
	share := filepath.Join(t.TempDir(), "usr", "local", "share")
	h.manDir = filepath.Join(share, "man")
	if err := documentation.Install(h.manDir); err != nil {
		t.Fatal(err)
	}
	return h, share
}

func manualPages(t *testing.T, manDir string) []string {
	t.Helper()
	pages, err := filepath.Glob(filepath.Join(manDir, "man1", "pb*.1"))
	if err != nil || len(pages) == 0 {
		t.Fatal("bundled manual fixture missing", err)
	}
	return pages
}

func assertUserDataGone(t *testing.T, h unixHost) {
	t.Helper()
	for _, path := range []string{statedir.Base(), statedir.RunDir(), h.binary, h.unitPath} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the uninstall: %v", path, err)
		}
	}
}
