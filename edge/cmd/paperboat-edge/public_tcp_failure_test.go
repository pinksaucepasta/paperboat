package main

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Visitors this node could not pass to the peer edge holding their name got a 503: a peer that keeps failing is one
// tracker event per streak and stage, not one per visitor; listener failures stay observed only.
func TestPeerForwardFailureIsOneEventPerStreak(t *testing.T) {
	reporter, events, err := reporting.NewRecordingReporter("paperboat-edge", nil)
	if err != nil {
		t.Fatal(err)
	}
	report := reportPublicTCPFailure(reporter)
	ctx := context.Background()
	unreachable := &forward.Failure{Stage: forward.StageDial, Err: errors.New("peer edge refused the link")}
	for i := 0; i < 1000; i++ {
		report(ctx, forward.StageDial, unreachable)
		report(ctx, "public_tcp_reconcile", unreachable)
	}
	if got := len(events()); got != 1 {
		t.Fatalf("1000 failed forwards: %d events, want 1", got)
	}
	report(ctx, forward.StageOpen, &forward.Failure{Stage: forward.StageOpen, Err: forward.ErrUnavailable})
	if got := len(events()); got != 2 {
		t.Fatalf("another stage: %d events, want 2", got)
	}
}
