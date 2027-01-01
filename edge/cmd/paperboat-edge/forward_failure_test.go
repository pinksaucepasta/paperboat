package main

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestForwardingDuringMaintenanceIsNoFailure(t *testing.T) {
	observed := 0
	reporter, _, err := reporting.NewRecordingReporter("paperboat-edge", func(reporting.Fault) { observed++ })
	if err != nil {
		t.Fatal(err)
	}
	failed := forwardFailure(reporter)
	failed("forward_lookup", control.ErrMaintenance)
	if observed != 0 {
		t.Fatalf("maintenance: %d failures", observed)
	}
	failed("forward_lookup", errors.New("holder lookup broke"))
	if observed != 1 {
		t.Fatalf("a real failure: %d failures", observed)
	}
}
