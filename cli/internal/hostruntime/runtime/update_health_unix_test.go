//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
)

type fixedAvailability struct{ observation *availability.Observation }

func (f fixedAvailability) Observation() *availability.Observation { return f.observation }

type fixedUpdater struct {
	status rootupdate.Status
	err    error
}

func (f fixedUpdater) UpdateState(context.Context) (rootupdate.Status, error) { return f.status, f.err }

// pb doctor reported every unix machine degraded because the availability service always said "unknown".
func TestUpdateHealthAvailabilityReportsTheUpdatersHealth(t *testing.T) {
	for _, tc := range []struct {
		name, reported, want string
		updater              fixedUpdater
	}{
		{"idle", "unknown", "healthy", fixedUpdater{status: rootupdate.Status{Version: "2026.11.08.4", Supported: true}}},
		{"restarting into an update", "unknown", "healthy", fixedUpdater{status: rootupdate.Status{Pending: &rootupdate.Pending{To: "2026.11.09.0"}}}},
		{"an update rolled back", "unknown", "healthy", fixedUpdater{status: rootupdate.Status{Last: &rootupdate.Outcome{Result: "rolled_back"}}}},
		{"paperboatd unreachable", "unknown", "recovery_required", fixedUpdater{err: adminapi.ErrUnavailable}},
		{"paperboatd wedged past the probe", "unknown", "recovery_required", fixedUpdater{err: context.DeadlineExceeded}},
		{"host service value kept", "healthy", "healthy", fixedUpdater{err: errors.New("must not be asked")}},
	} {
		source := fixedAvailability{&availability.Observation{UpdateHealth: tc.reported}}
		got := updateHealthAvailability{source, tc.updater}.Observation(context.Background())
		if got == nil || got.UpdateHealth != tc.want {
			t.Fatalf("%s: update health %+v, want %s", tc.name, got, tc.want)
		}
	}
	if got := (updateHealthAvailability{fixedAvailability{}, fixedUpdater{}}).Observation(context.Background()); got != nil {
		t.Fatalf("no availability observation yet, got %+v", got)
	}
}

type blockedUpdater struct{}

func (blockedUpdater) UpdateState(ctx context.Context) (rootupdate.Status, error) {
	<-ctx.Done()
	return rootupdate.Status{}, ctx.Err()
}

// A cancelled send or shutdown waited up to 2 s on a wedged updater because the probe ignored the caller's context.
// The caller ending says nothing about the updater, so the health stays "unknown" rather than "recovery_required".
func TestUpdateHealthAvailabilityStopsWithTheCallersContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	source := fixedAvailability{&availability.Observation{UpdateHealth: "unknown"}}
	started := time.Now()
	got := updateHealthAvailability{source, blockedUpdater{}}.Observation(ctx)
	if took := time.Since(started); took > 500*time.Millisecond || got == nil || got.UpdateHealth != "unknown" {
		t.Fatalf("returned %+v after %v, want update health left unknown at once", got, took)
	}
}
