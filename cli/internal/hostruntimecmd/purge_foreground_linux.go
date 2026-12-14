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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// foregroundPurgeAsRoot is a variable so tests run the purge unprivileged.
var foregroundPurgeAsRoot = func() bool { return os.Geteuid() == 0 }

// foregroundBinary is where pb install puts pb on a machine without systemd (installBinaryOnly, as root).
var foregroundBinary = "/usr/local/bin/pb"

// foregroundStatePaths is a unit-less supervisor's state: its socket-owner runtime directory, statedir.Base() and
// RunDir(). The binary is not among them: it may be the pb running this step (G-07). An installed machine's layout,
// binary included, is removed by hostinstall.Uninstall after paperboatd's OpUninstall.
func foregroundStatePaths() []string {
	return []string{filepath.Join(os.TempDir(), "paperboat-"+strconv.Itoa(os.Geteuid())), statedir.Base(), statedir.RunDir()}
}

// purgeForegroundState removes a leftover unit-less supervisor's state on a machine without systemd, then fails
// naming anything still there.
func purgeForegroundState() error {
	if !NoSystemd() {
		return nil
	}
	var result error
	for _, path := range foregroundStatePaths() {
		if err := removeContainerPath(path); err != nil {
			result = errors.Join(result, err)
		}
	}
	var left []string
	for _, path := range foregroundStatePaths() {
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

// ForegroundBinaryLeft names the pb a non-root uninstall must remove on a machine without systemd: the account's own
// ~/.local/bin/pb in user mode, else the container's root-owned one, which it cannot remove (empty when there is none,
// or when root runs it): uninstall must not report success over it (G-07 user mode).
func ForegroundBinaryLeft() string {
	if foregroundPurgeAsRoot() || !NoSystemd() {
		return ""
	}
	if path := userCommandPath(); usermode.Enabled() && path != "" {
		if _, err := os.Lstat(path); err == nil {
			return path // the account's own pb (installBinaryOnly in user mode): uninstall removes it
		}
	}
	if _, err := os.Lstat(foregroundBinary); err != nil {
		return ""
	}
	return foregroundBinary
}
