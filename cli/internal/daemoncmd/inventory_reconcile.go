package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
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
	workspaceProblem string        // logged once per change
	applied          *appliedNames // what local access was last given without an error; nil: nothing

	// servicesOf is the machines the services were last listed for (servicesKey). Only the inventory pass uses it.
	servicesOf []string
}

type appliedNames struct {
	own      []api.UserMachine
	teams    map[string][]api.UserMachine
	selected string
	names    daemonrpc.MachineNames
}

// reconcile asks the server for reads and reuses the rest. A machine that comes, goes or changes hands moves no
// services topic of its own, so the services are listed again for that too.
func (r *inventoryReconciler) reconcile(ctx context.Context, own []api.UserMachine, reads localdaemon.Reads) error {
	var services []api.MachineServicesMachine
	listed, teamsHeld := false, false
	if reads&(localdaemon.ReadMachines|localdaemon.ReadWorkspaces|localdaemon.ReadServices) != 0 {
		credential, err := r.credential(ctx)
		if err != nil {
			return fmt.Errorf("refresh local machine access credentials: %w", coordinatorOperationFailure("credentials", err))
		}
		listServices := func() (err error) {
			listed = true
			services, err = r.client(credential).MachineServices(ctx)
			return err
		}
		held := r.servicesOf
		r.servicesOf = nil // until the reads below succeeded
		_, teams := r.teams.held()
		var servicesErr error
		var wait sync.WaitGroup
		if reads&localdaemon.ReadServices != 0 || !slices.Equal(held, servicesKey(own, teams)) {
			wait.Go(func() { servicesErr = listServices() })
		}
		_, sharedErr := r.teams.join(ctx, own, func(workspace string) (*api.Client, error) {
			client := r.client(credential)
			return client, client.SetWorkspace(workspace)
		}, reads&localdaemon.ReadWorkspaces != 0)
		wait.Wait()
		_, teams = r.teams.held()
		key := servicesKey(own, teams)
		if !listed && !slices.Equal(held, key) {
			servicesErr = listServices()
		}
		if servicesErr != nil {
			return fmt.Errorf("refresh authorized local browser services: %w", coordinatorOperationFailure("browser_services", servicesErr))
		}
		r.servicesOf = key
		// A team lookup failure must not take the account's own machines offline.
		if sharedErr != nil {
			diagnosticlog.TryWarn("machines shared by teams are unavailable; keeping the last known ones", "error", sharedErr)
			teamsHeld = serverFailed(sharedErr)
		}
	}
	_, teams := r.teams.held()
	err := r.apply(func(selected string) error {
		next := &appliedNames{own: own, teams: teams, selected: selected, names: r.teams.names(selected, own)}
		// The coordinator can have lost the machine guard since: then it is applied, and reported, again.
		if !listed && r.applied != nil && reflect.DeepEqual(r.applied, next) && r.coordinator.ReconcileStatus(ctx) == nil {
			return nil
		}
		r.applied = nil
		machines, names := mergeSharedMachines(own, flatten(teams)), next.names
		if listed {
			if err := r.coordinator.ApplyNamedMachines(ctx, machines, services, names); err != nil {
				return err
			}
		} else if _, err := r.coordinator.ApplyHeldServices(ctx, machines, names); err != nil {
			return err
		}
		r.applied = next
		return nil
	})
	switch {
	case !teamsHeld:
		return err
	case err == nil:
		return localdaemon.TeamMachinesHeldError{}
	}
	return errors.Join(err, localdaemon.TeamMachinesHeldError{})
}

// serverFailed reports whether any of err's causes is the server not answering or answering with an error of its own,
// which a later request can get past; a refusal stays one.
func serverFailed(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), serverFailed)
	}
	var request *url.Error
	var unreadable *api.ResponseDecodeError
	var answer *api.APIError
	return errors.As(err, &request) || errors.As(err, &unreadable) || errors.As(err, &answer) && answer.Retryable()
}

// servicesKey is what decides whose services the server lists, for every machine this account sees.
func servicesKey(own []api.UserMachine, teams map[string][]api.UserMachine) []string {
	var key []string
	for _, machine := range append(slices.Clone(own), flatten(teams)...) {
		key = append(key, fmt.Sprintf("%q %d %q %q %t %t %q", machine.ID, machine.InstallationGeneration, machine.Alias, machine.State, machine.Online, machine.NetworkApproved, machine.Permissions))
	}
	return key
}

// applyWorkspace names the machines of the last pass after the workspace `pb switch` just saved, without a server
// request; false when that workspace was not in the last lookup or local access refused it.
func (r *inventoryReconciler) applyWorkspace(ctx context.Context) bool {
	applied := false
	err := r.apply(func(selected string) error {
		if r.applied == nil || !r.teams.answers(selected) {
			return nil
		}
		next := *r.applied
		next.selected, next.names = selected, r.teams.names(selected, next.own)
		machines, names := mergeSharedMachines(next.own, flatten(next.teams)), next.names
		r.applied = nil
		var err error
		if applied, err = r.coordinator.ApplyHeldServices(ctx, machines, names); err == nil && applied {
			r.applied = &next
		}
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
