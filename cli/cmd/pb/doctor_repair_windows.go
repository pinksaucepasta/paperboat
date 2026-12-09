//go:build windows

package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

func platformDoctorRepair(ctx context.Context) error {
	return repairEnrolled(ctx, hostruntimecmd.EnrolledInstallation, hostruntimecmd.RepairManagedHost)
}

// platformDoctorStartDaemon has nothing to do on Windows: installService starts the service it checks.
func platformDoctorStartDaemon(context.Context) error { return nil }
