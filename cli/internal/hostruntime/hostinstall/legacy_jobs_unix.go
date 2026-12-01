//go:build !windows

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// legacyLaunchDaemons is where releases before carrier generations declared their hostd job.
var legacyLaunchDaemons = "/Library/LaunchDaemons"

// retireLegacyMacJobs stops and removes launchd jobs of this account left by an older release layout, before the
// new roles start. 2026.11.19 declared hostd as com.pinksaucepasta.paperboat.hostd.u<uid> (no generation suffix);
// the inventory treats a label without a generation as a fixed role and keeps it, so that hostd kept running,
// holding the helper listen address (127.0.0.1:47281) and the old runtime state, and the new generation's hostd
// could not start: install rolled back (2026.12.01.1, a Mac upgraded from 2026.11.19). Booting the job out stops
// its process, which frees the port. Current labels always carry a generation, so this never touches them.
func retireLegacyMacJobs(ctx context.Context, runner service.Runner, uid int) ([]string, error) {
	labels := []string{service.HostdLabel + ".u" + strconv.Itoa(uid)}
	var retired []string
	var failures []error
	for _, label := range labels {
		plist := filepath.Join(legacyLaunchDaemons, label+".plist")
		if _, err := os.Lstat(plist); errors.Is(err, os.ErrNotExist) {
			continue
		}
		controller := service.LaunchdController{Runner: runner, UID: uid, Label: label}
		if err := controller.Remove(ctx, plist); err != nil {
			failures = append(failures, err)
			continue
		}
		if err := os.Remove(plist); err != nil && !errors.Is(err, os.ErrNotExist) {
			failures = append(failures, err)
			continue
		}
		retired = append(retired, label)
	}
	return retired, errors.Join(failures...)
}
