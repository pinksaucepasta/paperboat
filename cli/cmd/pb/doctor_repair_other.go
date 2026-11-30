//go:build !windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// platformDoctorRepair repairs the installed host service when it does not serve: the persisted declaration is
// applied again by the installed binary, with administrator approval.
func platformDoctorRepair(ctx context.Context) error {
	return repairDownHostd(ctx, daemoncmd.ProbeHostd, hostruntimecmd.RepairManagedHost)
}
