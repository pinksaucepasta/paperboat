//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"log/slog"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/carriercontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
)

// pruneWindowsSSHGenerations runs under the native installation lock after
// recovery and verification of the committed installation source. It preserves
// the current source even before the worker publishes its SSH target. Accepted
// connections across every worker epoch are owned and counted by the carrier.
func pruneWindowsSSHGenerations(ctx context.Context, carrier CarrierConfig, current installsource.Source) error {
	if current.Validate() != nil || current.Platform != "windows" || carrier.Validate() != nil {
		return ErrInvalidRequest
	}
	capability, err := ReadCarrierCapability(ctx, carrier)
	if err != nil {
		return err
	}
	defer clear(capability)
	control, err := carriercontrol.NewClient(carrier.ControlEndpoint, capability, carrier.Source.SHA256, carrier.OwnerSID)
	if err != nil {
		return err
	}
	generations, err := windowsopenssh.ListGenerations(ctx, carrier.OwnerSID)
	if err != nil {
		return err
	}
	for _, generation := range generations {
		if generation.Source.SHA256 == current.SHA256 {
			continue
		}
		if err := control.CheckSourceRetirement(ctx, generation.Source.SHA256); err != nil {
			if errors.Is(err, carriercontrol.ErrBusy) || errors.Is(err, carriercontrol.ErrFenced) {
				continue
			}
			return err
		}
		if err := windowsopenssh.RetireGeneration(ctx, generation); err != nil {
			return err
		}
	}
	return nil
}

// Seams for tests of retireWindowsSSHGenerationsExcept.
var (
	listWindowsSSHGenerations  = windowsopenssh.ListGenerations
	retireWindowsSSHGeneration = windowsopenssh.RetireGeneration
)

// retireWindowsSSHGenerationsExcept stops and removes every sshd generation not of keep, without the carrier's
// drain check: a rollback ends the failed version's connections with its other services. Best effort: a generation
// it cannot retire (a half-prepared one a crash left) must not stop the rollback; the reconcile prune retries it.
func retireWindowsSSHGenerationsExcept(ctx context.Context, ownerSID string, keep installsource.Source) {
	generations, err := listWindowsSSHGenerations(ctx, ownerSID)
	if err != nil {
		slog.Warn("rollback could not list sshd generations; the reconcile prune retires them", "error", err)
		return
	}
	for _, generation := range generations {
		if generation.Source.SHA256 == keep.SHA256 {
			continue
		}
		if err := retireWindowsSSHGeneration(ctx, generation); err != nil {
			slog.Warn("rollback could not retire an sshd generation; the reconcile prune retries it", "generation", generation.Generation, "error", err)
		}
	}
}
