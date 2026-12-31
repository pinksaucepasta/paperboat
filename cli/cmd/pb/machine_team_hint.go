package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// machineOtherWorkspacesBudget bounds the lookup in the account's other workspaces.
const machineOtherWorkspacesBudget = 5 * time.Second

// machineInWorkspaces is a machine name not found in the selected workspace that matches machines in
// several other workspaces: the user picks one with --workspace.
type machineInWorkspacesError struct {
	machine    string
	candidates []string // "<machine-id> (workspace <id>)"
	workspaces []string
}

func (e *machineInWorkspacesError) Error() string {
	return fmt.Sprintf("%s matches machines in several workspaces: %s. Choose one with --workspace (%s).", e.machine, strings.Join(e.candidates, ", "), strings.Join(e.workspaces, ", "))
}
func (e *machineInWorkspacesError) Unwrap() error { return resolver.ErrMachineAmbiguous }

type workspacesAnswer struct {
	items []clientapi.Workspace
	err   error
}

// askWorkspaces starts the list of the account's workspaces beside the lookup in the selected one, so a teammate's
// machine costs no round trip more; end drops it when the machine was found. answer is nil unless the running service
// says that the selected workspace has no machine of that name: otherwise the list would mostly be asked for nothing.
func askWorkspaces(ctx context.Context, client *api.Client, requested string) (answer <-chan workspacesAnswer, end func()) {
	if workspaceExplicit(ctx) || !unknownMachineName(ctx, requested) {
		return nil, func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	answers := make(chan workspacesAnswer, 1)
	// Its own client: the caller may bind client to another workspace while this one is dropped.
	own, err := client.ForWorkspace(client.Workspace())
	if err != nil {
		answers <- workspacesAnswer{err: err}
		return answers, cancel
	}
	go func() {
		defer safego.Report()
		page, err := own.ListWorkspaces(ctx)
		answers <- workspacesAnswer{page.Items, err}
	}()
	return answers, cancel
}

func unknownMachineName(ctx context.Context, requested string) bool {
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil {
		return false
	}
	// A service that has not read the machines yet (none at all) or cannot answer for this workspace says nothing.
	machines, known := workspaceSnapshotMachines(ctx, snapshot.Machines)
	return known && len(machines) > 0 && !slices.ContainsFunc(machines, func(m localapi.MachineStatus) bool {
		return m.ID == requested || strings.EqualFold(m.Alias, requested)
	})
}

// resolveInOtherWorkspaces is the decision of 2026-10-23 (coordinator, for the user): a name not found
// in the selected workspace, when the user did not choose a workspace explicitly, is looked up in every
// other workspace the account can use. One match is used: client is rebound to its workspace and one
// line names it. Several matches are refused with the candidates. An explicit --workspace always wins.
// Prior art: Tailscale resolves names only in the current tailnet; kubectl and gh need an explicit
// context. This is friendlier, but never guesses between several.
func resolveInOtherWorkspaces(ctx context.Context, client *api.Client, requested string, workspaces <-chan workspacesAnswer, notFound error) (api.UserMachine, error) {
	if !errors.Is(notFound, resolver.ErrMachineNotFound) || workspaceExplicit(ctx) {
		return api.UserMachine{}, notFound
	}
	lookup, cancel := context.WithTimeout(ctx, machineOtherWorkspacesBudget)
	defer cancel()
	var page workspacesAnswer
	if workspaces == nil {
		listed, err := client.ListWorkspaces(lookup)
		page = workspacesAnswer{listed.Items, err}
	} else {
		select {
		case page = <-workspaces:
		case <-lookup.Done():
			page.err = lookup.Err()
		}
	}
	if page.err != nil {
		return api.UserMachine{}, notFound
	}
	type match struct {
		machine   api.UserMachine
		workspace clientapi.Workspace
	}
	found := make([]*match, len(page.items))
	var asked errgroup.Group
	asked.SetLimit(machinesAtOnce)
	for i, workspace := range page.items {
		if workspace.ID == client.Workspace() {
			continue
		}
		asked.Go(func() error {
			scoped, err := client.ForWorkspace(workspace.ID)
			if err != nil {
				return nil
			}
			machines, err := scoped.ListUserMachinesFiltered(lookup, url.Values{"q": {requested}})
			if err != nil {
				return nil
			}
			if machine, err := resolveUserMachineIn(machines, requested); err == nil {
				found[i] = &match{machine, workspace}
			}
			return nil
		})
	}
	_ = asked.Wait()
	var matches []match
	for _, one := range found {
		if one != nil {
			matches = append(matches, *one)
		}
	}
	switch len(matches) {
	case 0:
		return api.UserMachine{}, notFound
	case 1:
		found := matches[0]
		if err := client.SetWorkspace(found.workspace.ID); err != nil {
			return api.UserMachine{}, err
		}
		_, _ = fmt.Fprintf(workspaceDependenciesOf(ctx).resolutionNotice, "%s (%s)\n", found.machine.Alias, describeWorkspace(found.workspace))
		return found.machine, nil
	}
	ambiguous := &machineInWorkspacesError{machine: requested}
	for _, found := range matches {
		ambiguous.candidates = append(ambiguous.candidates, found.machine.ID+" ("+describeWorkspace(found.workspace)+")")
		ambiguous.workspaces = append(ambiguous.workspaces, "--workspace "+found.workspace.ID)
	}
	return api.UserMachine{}, ambiguous
}

func describeWorkspace(workspace clientapi.Workspace) string {
	if workspace.Kind == "team" {
		return "team " + workspace.ID
	}
	return workspace.ID + " workspace"
}

// inThisMachinesTeam makes a tunnel command typed on a team's machine work in that team, whatever workspace pb switch
// selected, and says so: such a machine has tunnels of its team only. A workspace chosen for this command stays; the
// server refuses to create a tunnel in another one.
func inThisMachinesTeam(command *cobra.Command) {
	if command == nil {
		return
	}
	ctx := command.Context()
	if ctx == nil || workspaceExplicit(ctx) {
		return
	}
	id, err := tunnelDependenciesOf(ctx).machineID()
	if err != nil || id == "" {
		return
	}
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil {
		return
	}
	at := slices.IndexFunc(snapshot.Machines, func(m localapi.MachineStatus) bool { return m.ID == id })
	if at < 0 || snapshot.Machines[at].OwnerTeamID == "" {
		return
	}
	team := snapshot.Machines[at].OwnerTeamID
	if selected, _ := workspaceFromContext(ctx); selected == team {
		return
	}
	command.SetContext(context.WithValue(ctx, workspaceInvocationKey{}, team))
	notice := "This machine belongs to team " + team + ", so this uses that team's tunnels."
	if selector.ScreenActive() {
		selector.SetNotice(notice)
		return
	}
	_, _ = fmt.Fprintln(workspaceDependenciesOf(ctx).resolutionNotice, notice)
}
