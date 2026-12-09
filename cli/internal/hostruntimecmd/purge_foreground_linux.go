//go:build linux

package hostruntimecmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// foregroundPurgeAsRoot is a variable so tests run the purge unprivileged.
var foregroundPurgeAsRoot = func() bool { return os.Geteuid() == 0 }

// foregroundBinary is where pb install puts pb on a machine without systemd (installBinaryOnly, as root).
var foregroundBinary = "/usr/local/bin/pb"

// foregroundLayoutPaths is what a container's `pb daemon --foreground` and pb install create: the supervisor's
// state tree and socket directories (foregroundDirs), its session-owner runtime directory and the binary. None of
// it is named for an account, so the per-account sweep never saw it (G-07 stock root container: uninstall reported
// uninstalled:true and left all of it).
func foregroundLayoutPaths() []string { return foregroundLayoutPathsWith(true) }

// foregroundLayoutPathsWith leaves out the binary when withBinary is false: the binary may be the pb running this
// uninstall or reset, and every later step resolves it (G-07: removing it while the daemon stopped failed the
// system purge with "Could not remove /usr/local/bin/pb: no such file or directory", exit 1).
func foregroundLayoutPathsWith(withBinary bool) []string {
	paths := []string{filepath.Join(os.TempDir(), "paperboat-"+strconv.Itoa(os.Geteuid()))}
	if withBinary && foregroundPurgeAsRoot() {
		paths = append(paths, foregroundBinary) // a user's own pb goes with its per-user install
	}
	// TODO(l9-p5): paperboatd's container layout is statedir.Base() and RunDir(); reset/uninstall order is P5's.
	paths = append(paths, statedir.Base(), statedir.RunDir())
	return paths
}

// purgeForegroundLayout removes the container layout on a machine without systemd, for root or any user, then fails naming anything
// still there, so uninstall never reports success over it. It runs after the foreground daemon was stopped.
func purgeForegroundLayout() error { return purgeForegroundPaths(true) }

// purgeForegroundState is purgeForegroundLayout without the binary: a leftover supervisor's state, removed while
// the daemon stops. The binary goes last, in the system purge (or stays, for reset).
func purgeForegroundState() error { return purgeForegroundPaths(false) }

func purgeForegroundPaths(withBinary bool) error {
	if !NoSystemd() {
		return nil
	}
	var result error
	for _, path := range foregroundLayoutPathsWith(withBinary) {
		if err := removeContainerPath(path); err != nil {
			result = errors.Join(result, err)
		}
	}
	var left []string
	for _, path := range foregroundLayoutPathsWith(withBinary) {
		if remainingContainerPath(path) {
			left = append(left, path)
		}
	}
	if len(left) > 0 {
		result = errors.Join(result, withPurgeStage("final_inventory", fmt.Errorf("Paperboat container files remain: %s", strings.Join(left, ", "))))
	}
	return result
}

// removeContainerPath removes path without following a link at it; a directory that is a mount point (a state
// volume) is emptied and kept, since only the container's owner can remove the volume.
func removeContainerPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.Remove(path)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	var result error
	for _, entry := range entries {
		result = errors.Join(result, os.RemoveAll(filepath.Join(path, entry.Name())))
	}
	if result != nil {
		return result
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.EBUSY) {
		return err
	}
	return nil
}

// remainingContainerPath reports path still present, except an emptied mount point.
func remainingContainerPath(path string) bool {
	info, err := os.Lstat(path)
	if err != nil {
		return false
	}
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		return err != nil || len(entries) > 0
	}
	return true
}

// ForegroundBinaryLeft names the container's root-owned pb that a non-root uninstall cannot remove (empty when there
// is none, or when root runs it): uninstall must not report success over it (G-07 user mode).
func ForegroundBinaryLeft() string {
	if foregroundPurgeAsRoot() || !NoSystemd() {
		return ""
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		return ""
	}
	return foregroundBinary
}
