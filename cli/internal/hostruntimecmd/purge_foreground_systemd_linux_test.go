//go:build linux

package hostruntimecmd

import (
	"os"
	"testing"
)

// Restored from main (purge_foreground_linux_test.go): the container purge leaves a systemd machine alone; there the
// state belongs to the installed service, which hostinstall.Uninstall removes after paperboatd's OpUninstall.
func TestPurgeForegroundLayoutLeavesASystemdMachineAlone(t *testing.T) {
	useForegroundLayout(t)
	NoSystemd = func() bool { return false }
	if err := purgeForegroundState(); err != nil {
		t.Fatal(err)
	}
	for _, path := range append(foregroundStatePaths(), foregroundBinary) {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("a systemd machine's %s was touched: %v", path, err)
		}
	}
}
