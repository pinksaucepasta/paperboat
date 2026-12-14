//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// installPendingFile marks an install that has begun replacing files and has neither committed nor undone itself.
// Found while no install holds the install lock, the install was killed (SIGKILL, power loss): its kept previous
// copies (replaceFile's asides, which only that install made, see install) are put back. Old
// recoverInterruptedInstall (5de27f71b6) did the same from a journal; teleport-update likewise keeps the active
// version until a new one is confirmed (lib/autoupdate/agent/updater.go).
func installPendingFile() string { return filepath.Join(statedir.RootDir(), "install.pending") }

// RecoverInterrupted runs first in paperboatd (before the install record is read): it undoes a killed install and
// reports whether anything was put back, in which case paperboatd restarts on the restored binary. An install that
// is running holds the lock and finishes or undoes itself, so nothing is touched then.
func RecoverInterrupted(ctx context.Context) (restored bool, _ error) {
	if !exists(installPendingFile()) {
		return false, nil // the usual start: no lock taken (a container may have no lock folder yet)
	}
	release, err := installlock.Try()
	if errors.Is(err, installlock.ErrBusy) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = release() }()
	return newUnixHost().recoverInterrupted(ctx)
}

// recoverInterrupted puts back what a killed install replaced; the caller holds the install lock. A first install
// kept no previous copies: what it installed stays (there is nothing to go back to; `pb install` or `pb uninstall`
// finishes the job). The mark stays until everything is back, so the next start tries again.
func (h unixHost) recoverInterrupted(ctx context.Context) (restored bool, _ error) {
	if !exists(installPendingFile()) {
		return false, nil
	}
	var result error
	unitRestored := false
	for _, path := range []string{h.unitPath, statedir.InstallFile(), h.link, h.binary} {
		if path == "" || !exists(previousCopy(path)) {
			continue
		}
		//paperboat:allow-source-policy atomic-replacement owner=hostinstall reason=install-rollback-restores-previous-file
		if err := os.Rename(previousCopy(path), path); err != nil {
			result = errors.Join(result, err)
			continue
		}
		restored, unitRestored = true, unitRestored || path == h.unitPath
	}
	if unitRestored && h.managedUnit {
		result = errors.Join(result, h.forgetUnit(ctx)) // systemd reads the restored unit
	}
	if result != nil {
		return restored, result
	}
	if err := os.Remove(installPendingFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return restored, err
	}
	return restored, nil
}
