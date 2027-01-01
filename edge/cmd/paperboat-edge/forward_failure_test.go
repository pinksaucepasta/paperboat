package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestForwardingDuringMaintenanceIsNoFailure(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	failed := forwardFailure(reporter)
	failed("forward_lookup", control.ErrMaintenance)
	if got := len(events()); got != 0 {
		t.Fatalf("maintenance: %d events", got)
	}
	failed("forward_lookup", errors.New("holder lookup broke"))
	if got := len(events()); got != 1 {
		t.Fatalf("a real failure: %d events", got)
	}
}
