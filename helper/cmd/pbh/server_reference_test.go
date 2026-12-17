package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// A failure shows, reports and stores one reference: the one the server answered the failed request under, else the
// process's own.
func TestWithServerReferencePrefersTheAnsweredOne(t *testing.T) {
	process, answered := reporting.Reference(), reporting.Reference()
	ctx := reporting.WithSupportReference(context.Background(), process)
	refused := fmt.Errorf("check: %w", containers.ResponseError{Step: "check for an update", Status: 426, SupportReference: answered})
	if got := reporting.SupportReference(withServerReference(ctx, refused)); got != answered {
		t.Fatalf("reference %q, want the answered %q", got, answered)
	}
	if got := reporting.SupportReference(withServerReference(ctx, fmt.Errorf("local failure"))); got != process {
		t.Fatalf("reference %q, want the process's %q", got, process)
	}
}
