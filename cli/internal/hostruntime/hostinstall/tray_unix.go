//go:build linux || darwin

package hostinstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
)

// The menu bar app (cmd/pb-tray) rides inside pb (internal/traybin). paperboatd places it on every start
// (EnsureTray): a first install, each update and a rollback all leave the app of the running pb in place, and its
// login item for every account. Uninstall removes both (removeTray). Nothing of it is per account except the
// account's own Open at Login choice, which the app keeps in the account's configuration folder: harmless to a later
// install, which honours it.

// writeTrayFile writes data to path (root-owned, mode) unless it already holds exactly that, creating parents
// 0755. It reports whether it wrote.
func writeTrayFile(path string, data []byte, mode os.FileMode) (bool, error) {
	// Same bytes and mode: nothing to do. A leftover with the right bytes but another mode is written again.
	if info, err := os.Stat(path); err == nil && info.Mode().Perm() == mode.Perm() {
		if current, err := os.ReadFile(path); err == nil && bytes.Equal(current, data) {
			return false, nil
		}
	}
	if err := makeTrayDir(filepath.Dir(path)); err != nil {
		return false, err
	}
	if err := atomicfile.Write(path, data, ownedBy(mode)); err != nil {
		return false, fmt.Errorf("writing %s: %w", path, err)
	}
	return true, nil
}

// makeTrayDir creates dir and its missing parents open to every account (0755) whatever paperboatd's umask (077):
// desktop sessions read the autostart and launcher entries and run the app as their own account.
func makeTrayDir(dir string) error {
	if _, err := os.Stat(dir); err == nil {
		return nil
	}
	if err := makeTrayDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("creating %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		return fmt.Errorf("opening %s to every account: %w", dir, err)
	}
	return nil
}

// removeTrayFile removes one placed file; an absent one is fine.
func removeTrayFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing %s: %w", path, err)
	}
	return nil
}

// stopTrayProcesses ends every running copy of the app, whichever account runs it: with the app removed its feed
// cannot start again, and a copy left running would show "Paperboat isn't available" until its account logs out.
func stopTrayProcesses(ctx context.Context, executable string) error {
	all, err := processExecutables(ctx)
	if err != nil {
		return fmt.Errorf("listing running menu bar apps: %w", err)
	}
	var result error
	for pid, process := range all {
		if pid > 1 && pid != os.Getpid() && strings.TrimSuffix(process.exe, " (deleted)") == executable { // replaced by an update
			if err := syscall.Kill(pid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
				result = errors.Join(result, fmt.Errorf("stopping the menu bar app (process %d): %w", pid, err))
			}
		}
	}
	return result
}
