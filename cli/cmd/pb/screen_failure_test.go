package main

import (
	"context"
	"errors"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

func TestScreenFailureIsReportedWithItsReference(t *testing.T) {
	var faults []errorreport.Fault
	restore := errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) { faults = append(faults, f) })
	defer restore()
	reference := supportref.New()
	ctx := supportref.WithContext(context.Background(), reference)
	reportScreenFailure(ctx, errors.Join(errors.New("PRIVATE unavailable"), syscall.EIO))
	if len(faults) != 1 || faults[0].Errno != int(syscall.EIO) || faults[0].SupportReference != reference {
		t.Fatalf("screen failure not correlated: %+v", faults)
	}
	reportScreenFailure(ctx, context.Canceled)
	if len(faults) != 1 {
		t.Fatalf("a cancellation was reported: %+v", faults)
	}
}
