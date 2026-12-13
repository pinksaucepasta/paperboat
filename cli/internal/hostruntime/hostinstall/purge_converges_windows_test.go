//go:build windows

package hostinstall

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main 15fc66e584 TestWindowsPurgeConvergesWhileAnOldCLIIsRunning onto the one-service Uninstall
// (paperboat_service_windows.go): Uninstall ends every process running from the installed pb.exe before it removes
// the install root, so a purge with an old CLI still running from the install converges in one run. The pieces
// (terminateInstalledProcesses, removeOwnedTree) are tested separately in
// uninstall_running_image_windows_test.go; this pins the order inside Uninstall itself: with the order reversed the
// root would go with the image moved aside and registered for deletion at the restart, and the old CLI would
// still be running when Uninstall returned. The installed-binary seam and a temporary state base keep it off the
// real Program Files and ProgramData trees, so it runs on a runner other elevated tests have used.
func TestWindowsPurgeConvergesWhileAnOldCLIIsRunning(t *testing.T) {
	requireElevatedForOwnedTree(t)

	root := filepath.Join(longPathTempDir(t), "Paperboat")
	bin := filepath.Join(root, "bin")
	image := filepath.Join(bin, "pb.exe")
	for _, dir := range []string{root, bin} {
		if err := ensureWindowsDirectoryDACL(dir, statedir.WindowsBinaryDACL); err != nil {
			t.Fatal(err)
		}
	}
	previousPath := installedBinaryPath
	installedBinaryPath = func() string { return image }
	t.Cleanup(func() { installedBinaryPath = previousPath })
	state := filepath.Join(t.TempDir(), "state")
	t.Cleanup(statedir.SetBaseForTest(state, filepath.Join(t.TempDir(), "run")))

	machine := fakeMachineIntegration(t)
	exited, _ := startRunningImage(t, image)
	registered := recordRestartDeletions(t)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := Uninstall(ctx); err != nil {
		t.Fatalf("uninstall with an old CLI still running from the install: %v", err)
	}
	// L1/L2: the uninstall takes the command off the machine PATH and the firewall group away.
	if len(machine.pathRemoved) != 1 || machine.pathRemoved[0] != bin || machine.firewallRemovals != 1 {
		t.Fatalf("PATH removed %v, firewall removals %d; want %s and 1", machine.pathRemoved, machine.firewallRemovals, bin)
	}
	waitImageExited(t, exited)
	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("the install root is still there: %v", err)
	}
	if len(*registered) != 0 {
		t.Fatalf("files were left to the restart although the old CLI was ended first: %v", *registered)
	}
}
