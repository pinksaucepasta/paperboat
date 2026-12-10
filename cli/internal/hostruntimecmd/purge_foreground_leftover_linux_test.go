//go:build linux

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main (purge_foreground_linux_test.go): the container purge never reports success over anything it
// left behind; its final inventory fails naming what remains.
func TestPurgeForegroundLayoutFailsWhileAnythingRemains(t *testing.T) {
	useForegroundLayout(t)
	if os.Geteuid() == 0 {
		t.Skip("root removes a read-only directory's entries")
	}
	// A directory the purge cannot empty stands in for anything left behind.
	locked := filepath.Join(statedir.Base(), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	err := purgeForegroundState()
	var staged purgeStageFailure
	if !errors.As(err, &staged) || staged.stage != "final_inventory" || !strings.Contains(staged.cause.Error(), statedir.Base()) {
		t.Fatalf("purge reported success over a leftover, or did not name it: %v", err)
	}
}
