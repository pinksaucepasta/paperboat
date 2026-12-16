package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/workspacepref"
)

// privateAccessPermission is the team machine capability that lets a member reach the machine's
// private TCP services.
const privateAccessPermission = "private_access"

// managedSSHPermission is the team machine capability that lets a member open managed SSH to it.
const managedSSHPermission = "managed_ssh"

// personalWorkspace is the selector of the account's own machines (shared/client/api Workspace ID).
const personalWorkspace = "personal"

const (
	// A team lookup must not eat the inventory refresh's own time budget.
	sharedMachinesBudget       = 5 * time.Second
	maximumConcurrentTeamReads = 4
)

// teamSharedMachines remembers the last good answer: a slow or failed team lookup keeps the
// machines already offered instead of withdrawing them for a refresh and letting flows flap.
type teamSharedMachines struct {
	mu     sync.Mutex
	last   map[string][]api.UserMachine // by team workspace
	lastAt time.Time
}

// sharedMachinesMaxAge is how long the last good team answer stands in for failed lookups: past it a team's machines
// leave local access, so a membership the server has since ended is not offered on.
const sharedMachinesMaxAge = 15 * time.Minute

// join adds to the account's own machines every machine a team shared with this account together
// with private access, so a permitted member reaches it by name and by its 127.100.x.y address
// exactly like an own machine. A machine without that permission stays out of the topology: the
// server also refuses its flows, this keeps it from being offered at all. A failed lookup is
// returned next to the machines still known, so own machines never go offline because of it.
func (c *teamSharedMachines) join(ctx context.Context, own []api.UserMachine, scoped func(workspace string) (*api.Client, error)) ([]api.UserMachine, error) {
	ctx, cancel := context.WithTimeout(ctx, sharedMachinesBudget)
	defer cancel()
	shared, err := listTeamSharedMachines(ctx, scoped)
	c.mu.Lock()
	switch {
	case err == nil:
		c.last, c.lastAt = shared, time.Now()
	case time.Since(c.lastAt) > sharedMachinesMaxAge:
		c.last = nil
	}
	shared = c.last
	c.mu.Unlock()
	return mergeSharedMachines(own, flatten(shared)), err
}

// names says which machine each local name means: only the selected workspace's machines carry names, as on the
// phone; the other workspaces' machines keep their 127.100 addresses (pb access --workspace reaches them by ID).
func (c *teamSharedMachines) names(selected string, own []api.UserMachine) daemonrpc.MachineNames {
	c.mu.Lock()
	defer c.mu.Unlock()
	machines := own
	if selected != personalWorkspace {
		machines = c.last[selected]
	}
	return daemonrpc.NameMachines(namedMachines(machines))
}

// activeWorkspace is the workspace `pb switch` saved for the signed-in account, read from the record pb switch
// writes (workspacepref); personal when none is saved. A record it cannot read is returned as the error, with
// personal, so pb doctor says why names follow the personal workspace.
func activeWorkspace(cfg *config.Config, store config.ProfileStore) (string, error) {
	profile, err := store.Load(cfg.ServerURL)
	if err != nil {
		return personalWorkspace, fmt.Errorf("read the signed-in account: %w", err)
	}
	selected, err := workspacepref.LoadActive(cfg, cfg.ServerURL, profile.Account.ID)
	if err != nil || selected == "" {
		return personalWorkspace, err
	}
	return selected, nil
}

// flatten lists every team's machines in team order, so an unchanged answer gives an unchanged snapshot.
func flatten(byTeam map[string][]api.UserMachine) []api.UserMachine {
	var machines []api.UserMachine
	for _, team := range slices.Sorted(maps.Keys(byTeam)) {
		machines = append(machines, byTeam[team]...)
	}
	return machines
}

func mergeSharedMachines(own, shared []api.UserMachine) []api.UserMachine {
	known := make(map[string]bool, len(own)+len(shared))
	for _, machine := range own {
		known[machine.ID] = true
	}
	machines := slices.Clone(own)
	for _, machine := range shared {
		if known[machine.ID] || !slices.Contains(machine.Permissions, privateAccessPermission) {
			continue
		}
		known[machine.ID] = true
		machines = append(machines, machine)
	}
	return machines
}

func listTeamSharedMachines(ctx context.Context, scoped func(workspace string) (*api.Client, error)) (map[string][]api.UserMachine, error) {
	root, err := scoped("")
	if err != nil {
		return nil, fmt.Errorf("list Paperboat workspaces: %w", err)
	}
	page, err := root.ListWorkspaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list Paperboat workspaces: %w", err)
	}
	var teams []string
	for _, workspace := range page.Items {
		if workspace.Kind == "team" {
			teams = append(teams, workspace.ID)
		}
	}
	results := make([][]api.UserMachine, len(teams))
	failures := make([]error, len(teams))
	semaphore := make(chan struct{}, maximumConcurrentTeamReads)
	var wait sync.WaitGroup
	for index, team := range teams {
		wait.Add(1)
		go func() {
			defer wait.Done()
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			client, err := scoped(team)
			if err != nil {
				failures[index] = err
				return
			}
			machines, err := client.ListUserMachines(ctx)
			var unavailable *api.WorkspaceAccessError
			if errors.As(err, &unavailable) {
				return // the team was removed or suspended since the list above
			}
			if err != nil {
				failures[index] = fmt.Errorf("list machines shared by team %q: %w", team, err)
				return
			}
			results[index] = machines
		}()
	}
	wait.Wait()
	if err := errors.Join(failures...); err != nil {
		return nil, err
	}
	shared := make(map[string][]api.UserMachine, len(teams))
	for index, team := range teams {
		shared[team] = results[index]
	}
	return shared, nil
}

// sshMachines is the machines teams shared with this account together with managed SSH, from the last
// good lookup. They are not in the private-access topology (join), only in the OpenSSH aliases.
func (c *teamSharedMachines) sshMachines() []api.UserMachine {
	c.mu.Lock()
	defer c.mu.Unlock()
	var machines []api.UserMachine
	for _, machine := range flatten(c.last) {
		if slices.Contains(machine.Permissions, managedSSHPermission) {
			machines = append(machines, machine)
		}
	}
	return machines
}
