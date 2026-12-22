package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// inventoryReconciler is the inventory pass's local part: the machines, the machines teams share and every machine's
// services become this computer's names, listeners and browser routes.
type inventoryReconciler struct {
	credential  func(context.Context) (config.Credential, error)
	client      func(config.Credential) *api.Client
	teams       *teamSharedMachines
	coordinator *Coordinator
	workspace   func() (string, error) // activeWorkspace

	// naming is held from reading the saved workspace until its names are applied, so a pass that read it before a
	// pb switch never puts the old names back.
	naming           sync.Mutex
	workspaceProblem string // logged once per change
}

func (r *inventoryReconciler) reconcile(ctx context.Context, own []api.UserMachine) error {
	credential, err := r.credential(ctx)
	if err != nil {
		return fmt.Errorf("refresh local machine access credentials: %w", coordinatorOperationFailure("credentials", err))
	}
	var machines []api.UserMachine
	var sharedErr error
	var wait sync.WaitGroup
	wait.Go(func() {
		machines, sharedErr = r.teams.join(ctx, own, func(workspace string) (*api.Client, error) {
			client := r.client(credential)
			return client, client.SetWorkspace(workspace)
		})
	})
	services, err := r.client(credential).MachineServices(ctx)
	wait.Wait()
	if err != nil {
		return fmt.Errorf("refresh authorized local browser services: %w", coordinatorOperationFailure("browser_services", err))
	}
	// A team lookup failure must not take the account's own machines offline.
	if sharedErr != nil {
		diagnosticlog.TryWarn("machines shared by teams are unavailable; keeping the last known ones", "error", sharedErr)
	}
	return r.apply(func(selected string) error {
		return r.coordinator.ApplyNamedMachines(ctx, machines, services, r.teams.names(selected, own))
	})
}

// applyWorkspace names the machines of the last pass after the workspace `pb switch` just saved, without a server
// request; false when that workspace was not in the last lookup or local access refused it.
func (r *inventoryReconciler) applyWorkspace(ctx context.Context) bool {
	applied := false
	err := r.apply(func(selected string) error {
		names, held := r.teams.heldNames(selected)
		if !held {
			return nil
		}
		var err error
		applied, err = r.coordinator.ApplyNames(ctx, names)
		return err
	})
	var pending localdaemon.LocalAccessPendingError
	return applied && (err == nil || errors.As(err, &pending)) // the pass that follows reports a pending step
}

func (r *inventoryReconciler) apply(project func(selected string) error) error {
	r.naming.Lock()
	defer r.naming.Unlock()
	selected, workspaceErr := r.workspace()
	problem := ""
	if workspaceErr != nil {
		if problem = workspaceErr.Error(); problem != r.workspaceProblem {
			diagnosticlog.TryWarn("the workspace pb switch saved could not be read; local machine names follow the personal workspace", "error", workspaceErr)
		}
	}
	r.workspaceProblem = problem
	if err := project(selected); err != nil {
		return localAccessStepped(err)
	}
	if workspaceErr != nil {
		return localdaemon.LocalAccessPendingError{Step: "workspace_preference", Detail: problem}
	}
	if step := r.coordinator.PendingLocalAccessStep(); step != "" {
		return localdaemon.LocalAccessPendingError{Step: step, Detail: r.coordinator.PendingLocalAccessDetail()}
	}
	return nil
}
