//go:build darwin || linux || windows

package runtime

import (
	"context"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
)

// updateStateSource is paperboatd's update state (adminUpdateState); tests give a fixed one.
type updateStateSource interface {
	UpdateState(context.Context) (rootupdate.Status, error)
}

// updateHealthAvailability fills the availability observation's update health from paperboatd's updater. The
// availability service reports "unknown" on Unix; doctor reads that as degraded on every machine. The Windows host
// service reports its own value, which is kept.
type updateHealthAvailability struct {
	source interface {
		Observation() *availability.Observation
	}
	updater updateStateSource
}

func (a updateHealthAvailability) Observation(ctx context.Context) *availability.Observation {
	observation := a.source.Observation()
	if observation == nil || observation.UpdateHealth != "unknown" {
		return observation
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if _, err := a.updater.UpdateState(probe); err != nil {
		if ctx.Err() != nil {
			return observation // the caller ended (shutdown, send timeout), which says nothing about the updater
		}
		// paperboatd not answering needs a service restart, the same recovery doctor names.
		observation.UpdateHealth = "recovery_required"
		return observation
	}
	// rootupdate restores the previous build itself when an update fails, so the running version is fine.
	observation.UpdateHealth = "healthy"
	return observation
}
