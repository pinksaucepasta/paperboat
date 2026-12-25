package main

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

// reportScreenFailure reports a question box failure that no caller receives (selector.ReportFailure).
func reportScreenFailure(ctx context.Context, err error) {
	if errorreport.HTTPAttemptObserved(err) {
		return
	}
	fault := errorreport.ProjectFault(ctx, "paperboat-cli", "command", "lifecycle", "local_access_failed", err)
	if fault.Outcome != "canceled" {
		errorreport.Current().ObserveFailure(ctx, "paperboat-cli", "command", "lifecycle", "local_access_failed", err)
	}
}
