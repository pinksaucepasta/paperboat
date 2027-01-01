package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
)

// A running daemon's round is taken over, so there is one prober; without one the worker measures itself.
func TestWorkerRelayTimesComeFromTheDaemonWhenItRuns(t *testing.T) {
	targets := []netlatency.Target{{NodeID: "a", Address: "192.0.2.1:1"}}
	dialed := 0
	dial := func(context.Context, string) error { dialed++; return nil }
	got := relayTimes(t.Context(), targets, func(context.Context, []netlatency.Target) ([]netlatency.Measurement, error) {
		return []netlatency.Measurement{{NodeID: "a", RTTMillis: 7}, {NodeID: "not_asked", RTTMillis: 3}}, nil
	}, dial)
	if len(got) != 1 || got[0].RTTMillis != 7 || dialed != 0 {
		t.Fatalf("with a daemon: %v, %d dials", got, dialed)
	}
	got = relayTimes(t.Context(), targets, func(context.Context, []netlatency.Target) ([]netlatency.Measurement, error) {
		return nil, errors.New("no daemon")
	}, dial)
	if len(got) != 1 || got[0].NodeID != "a" || dialed == 0 {
		t.Fatalf("without a daemon: %v, %d dials", got, dialed)
	}
}
