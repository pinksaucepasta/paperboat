package daemoncmd

import (
	"context"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/exitnode"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// newExitRule plugs this OS user's exit node selection into the LAN route table. A change of state is logged:
// an exit that went offline or was withdrawn stops carrying traffic, and the log and pb exit status say so.
func newExitRule(stateRoot string, lan *lanroute.Router) *exitnode.Rule {
	rule := exitnode.NewRule(exitnode.Path(stateRoot), lanroute.LocalPrefixes, func(status exitnode.Status) {
		diagnosticlog.TryInfo("exit node state changed", "state", string(status.State), "machine_id", status.MachineID)
	})
	lan.SetExit(rule)
	return rule
}

// exitObservingServices hands each fresh viewer snapshot to the exit rule before the coordinator applies it, so a
// withdrawn offer or policy stops the exit at once instead of at the next machine reconcile.
type exitObservingServices struct {
	serviceApplier
	exit *exitnode.Rule
}

func (e exitObservingServices) ApplyServices(ctx context.Context, services []api.MachineServicesMachine) error {
	e.exit.ObserveServices(services)
	return e.serviceApplier.ApplyServices(ctx, services)
}
