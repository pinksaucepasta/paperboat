package main

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/spf13/cobra"
)

// doctorRepairTimeout bounds each of paperboatd's repair (directories, ownership, host child restart) and going
// online, a little longer than the service's own bound so its answer arrives.
const doctorRepairTimeout = 6 * time.Minute

// platformDoctorRepair asks paperboatd to repair (re-create directories and ownership, restart the host child) and
// then to go online, which also undoes `pb service stop`. When an administrator stopped the service itself, the
// answer names the exact command that starts it (P-14: repair cannot start a stopped unit without root).
func platformDoctorRepair(ctx context.Context) error {
	for _, op := range []adminapi.Op{adminapi.OpRepair, adminapi.OpOnline} {
		opCtx, cancel := context.WithTimeout(ctx, doctorRepairTimeout)
		_, err := adminDo(opCtx, adminapi.Request{Op: op})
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
