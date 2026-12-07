//go:build linux

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Uninstall removes the /usr/local/bin/pb link into this account's own install; a pb link to anything else stays.
func TestPurgeRemovesTheCommandLinkIntoItsOwnInstall(t *testing.T) {
	root := t.TempDir()
	plan, err := newUnixPurgePlan("linux", 1000)
	if err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(plan.payloadPaths[0], "bin", "pb")
	plantFile(t, root, payload)
	foreign := "/opt/other/pb"
	plantFile(t, root, foreign)
	for link, target := range map[string]string{"/usr/local/bin/pb": payload, "/usr/bin/pb": foreign} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(link)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	sweep := testSweep(root, plan, newPurgeFake())
	var warnings []string
	sweep.warnings = &warnings
	_ = sweep.purgeAccount(context.Background())
	if _, err := os.Lstat(filepath.Join(root, "/usr/local/bin/pb")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the link into pb's own install is still there: %v", err)
	}
	assertPresent(t, root, "/usr/bin/pb", foreign)
}
