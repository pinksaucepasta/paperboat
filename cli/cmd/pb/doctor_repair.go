package main

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// doctorRepairTimeout bounds each of paperboatd's repair (directories, ownership, host child restart) and going
// online, a little longer than the service's own bound so its answer arrives.
const doctorRepairTimeout = 6 * time.Minute

// repairAdminDo sends a repair step to paperboatd, starting its stopped unit first; a variable for tests.
var repairAdminDo = daemoncmd.AdminDoStarting

// platformDoctorRepair asks paperboatd to repair (directories and ownership, the host child, PaperboatSshd on Windows)
// and then to go online, which also undoes `pb daemon stop`. A unit an administrator stopped is started first, with
// sudo where that needs root. Without an installation there is nothing to repair: the report says so.
func platformDoctorRepair(ctx context.Context) error {
	if installed, err := doctorDependenciesOf(ctx).serviceInstalled(ctx); err == nil && !installed {
		return nil
	}
	for _, op := range []adminapi.Op{adminapi.OpRepair, adminapi.OpOnline} {
		opCtx, cancel := context.WithTimeout(ctx, doctorRepairTimeout)
		_, err := repairAdminDo(opCtx, adminapi.Request{Op: op})
		cancel()
		if err != nil {
			return err
		}
	}
	return nil
}

// doctorRepairReadyWait is how long doctor --repair waits for the restarted host child's work socket.
var doctorRepairReadyWait = 60 * time.Second

// readDoctorSnapshotAfterRepair waits for the host child that paperboatd just restarted to answer.
func readDoctorSnapshotAfterRepair(command *cobra.Command) (localapi.Snapshot, error) {
	deadline := time.Now().Add(doctorRepairReadyWait)
	for {
		snapshot, err := readDoctorSnapshot(command)
		if err == nil || time.Now().After(deadline) || command.Context().Err() != nil {
			return snapshot, err
		}
		select {
		case <-command.Context().Done():
			return snapshot, err
		case <-time.After(500 * time.Millisecond):
		}
	}
}
