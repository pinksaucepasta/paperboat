//go:build !windows

package main

import (
	"context"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// platformDoctorRepair repairs the installed host service when it does not serve: the persisted declaration is
// applied again by the installed binary, with administrator approval.
func platformDoctorRepair(ctx context.Context) error {
	return repairDownHostd(ctx, daemoncmd.ProbeHostd, hostruntimecmd.RepairManagedHost)
}

// platformDoctorStartDaemon starts the installed local daemon unit when it is not running (pb service stop,
// systemctl stop): the install check before it starts nothing on Linux and macOS.
func platformDoctorStartDaemon(ctx context.Context) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return localdaemon.StartStoppedSystemService(ctx, executable)
}
