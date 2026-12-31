package daemoncmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/workspacepref"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
)

// privateAccessPermission is the team machine capability that lets a member reach the machine's
// private TCP services, or one of its published services.
const privateAccessPermission = "private_access"

// exitNodePermission is the permission to use a machine offered as an exit node.
const exitNodePermission = "exit_node"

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
	stale  bool // the last lookup failed: which teams there are is asked again
	// own and workspaces are the last good lookup's, for account.
	own        []api.UserMachine
	workspaces []clientapi.Workspace
	// inbox is the waiting Team Inbox requests by workspace, as last read.
	inbox map[string]int
	// me is the account as the server last answered for it: its name and whether it hides its email.
	me api.Me
}

// sharedMachinesMaxAge is how long the last good team answer stands in for failed lookups: past it a team's machines
// leave local access, so a membership the server has since ended is not offered on.
const sharedMachinesMaxAge = 15 * time.Minute

// join adds to the account's own machines every machine a team shared with this account together
// with private access or as an exit node, so a permitted member reaches it by name and by its 127.100.x.y address
// exactly like an own machine. A machine without either permission stays out of the topology: the
// server also refuses its flows, this keeps it from being offered at all. A failed lookup is
// returned next to the machines still known, so own machines never go offline because of it. Without workspaces it
// reads the machines of the teams it knows.
func (c *teamSharedMachines) join(ctx context.Context, own []api.UserMachine, scoped func(workspace string) (*api.Client, error), workspaces bool) ([]api.UserMachine, error) {
	ctx, cancel := context.WithTimeout(ctx, sharedMachinesBudget)
	defer cancel()
	c.mu.Lock()
	known := c.workspaces
	// A company sign-in runs out without a topic, so an account in such a team asks each time.
	if workspaces || c.stale || slices.ContainsFunc(known, func(w clientapi.Workspace) bool { return w.SSORequired }) {
		known = nil
	}
	c.mu.Unlock()
	lookup, err := listTeamSharedMachines(ctx, scoped, known)
	c.mu.Lock()
	c.own, c.stale = own, err != nil
	switch {
	case err == nil:
		c.last, c.lastAt, c.workspaces = lookup.machines, time.Now(), lookup.workspaces
	case time.Since(c.lastAt) > sharedMachinesMaxAge:
		c.last, c.workspaces = nil, nil
	}
	shared := c.last
	c.mu.Unlock()
	return mergeSharedMachines(own, flatten(shared)), err
}

// account is what the menu bar app shows: every workspace of the last lookup with its machines under their names
// there (personal: the account's own machines), and the Team Inbox requests waiting for signedIn in each. Those and
// whether it hides its email are read now with readInbox, else as last read; until read, the email is hidden. Nil before
// a lookup answered.
func (c *teamSharedMachines) account(ctx context.Context, signedIn config.Account, consoleURL string, readInbox bool, scoped func(workspace string) (*api.Client, error)) (*localapi.AccountStatus, error) {
	c.mu.Lock()
	if c.workspaces == nil {
		c.mu.Unlock()
		return nil, nil
	}
	account := &localapi.AccountStatus{ConsoleURL: consoleURL, Workspaces: make([]localapi.WorkspaceStatus, 0, len(c.workspaces))}
	for _, workspace := range c.workspaces {
		machines := c.own
		if workspace.ID != personalWorkspace {
			machines = c.last[workspace.ID]
		}
		names := make(map[string]string, len(machines))
		for _, machine := range machines {
			names[machine.ID] = machine.Alias
		}
		account.Workspaces = append(account.Workspaces, localapi.WorkspaceStatus{ID: workspace.ID, Name: workspace.Name, Kind: workspace.Kind, Machines: names, NeedsSignIn: workspace.NeedsSignIn(), SignedInUntil: workspace.SSOSignedInUntil})
	}
	held, me := c.inbox, c.me
	c.mu.Unlock()
	failures := make([]error, len(account.Workspaces))
	semaphore := make(chan struct{}, maximumConcurrentTeamReads)
	var wait sync.WaitGroup
	if readInbox || me.ID != signedIn.ID {
		wait.Go(func() {
			client, err := scoped(personalWorkspace)
			if err != nil {
				return
			}
			// A failed read keeps the last answer for this account.
			if read, err := client.Me(ctx); err == nil && read.ID == signedIn.ID {
				me = read
				c.mu.Lock()
				c.me = read
				c.mu.Unlock()
			}
		})
	}
	for index := range account.Workspaces {
		if account.Workspaces[index].NeedsSignIn {
			continue
		}
		if count, known := held[account.Workspaces[index].ID]; known && !readInbox {
			account.Workspaces[index].Inbox = count
			continue
		}
		wait.Go(func() {
			semaphore <- struct{}{}
			defer func() { <-semaphore }()
			client, err := scoped(account.Workspaces[index].ID)
			if err == nil {
				account.Workspaces[index].Inbox, err = client.PendingInboxCount(ctx, signedIn.ID)
			}
			failures[index] = err
		})
	}
	wait.Wait()
	known := me.ID == signedIn.ID
	account.DisplayName = signedIn.DisplayName
	if known {
		account.DisplayName = me.DisplayName
	}
	if known && !me.HideEmail {
		account.Email = signedIn.Email
	} else if strings.Contains(account.DisplayName, "@") {
		account.DisplayName = "" // a name that is an address stays hidden with it
	}
	for index, err := range failures {
		if signInDue(err) { // it ran out since the lookup: this is the first to hear it
			account.Workspaces[index].NeedsSignIn, account.Workspaces[index].Machines = true, map[string]string{}
			c.signInRanOut(account.Workspaces[index].ID)
			continue
		}
		var unavailable *api.WorkspaceAccessError
		var refused *api.APIError
		// A team left since the lookup has no Inbox, and neither has a sign-in with a scoped API token.
		if err != nil && !errors.As(err, &unavailable) && !(errors.As(err, &refused) && refused.Code == localapi.TokenScopeCode) {
			c.mu.Lock()
			c.inbox = nil // the next account reads them all
			c.mu.Unlock()
			return nil, fmt.Errorf("count Team Inbox requests of %q: %w", account.Workspaces[index].ID, err)
		}
	}
	counts := make(map[string]int, len(account.Workspaces))
	for _, workspace := range account.Workspaces {
		if !workspace.NeedsSignIn { // read once the account is signed in
			counts[workspace.ID] = workspace.Inbox
		}
	}
	c.mu.Lock()
	c.inbox = counts
	c.mu.Unlock()
	return account, nil
}

// signInRanOut marks team in the last lookup until the next one, and lists none of its machines.
func (c *teamSharedMachines) signInRanOut(team string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workspaces = withoutSignIn(c.workspaces, team)
	if _, known := c.last[team]; known {
		c.last = maps.Clone(c.last) // readers of held have the old one
		c.last[team] = nil
	}
}

// withoutSignIn is workspaces with team's company sign-in due.
func withoutSignIn(workspaces []clientapi.Workspace, team string) []clientapi.Workspace {
	workspaces = slices.Clone(workspaces)
	for index := range workspaces {
		if workspaces[index].ID == team {
			workspaces[index].SSORequired, workspaces[index].SSOSignedIn = true, nil
		}
	}
	return workspaces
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
	names := daemonrpc.NameMachines(namedMachines(machines))
	names.Workspace, names.DomainsUnknown = selected, c.workspaces == nil
	for _, workspace := range c.workspaces {
		if workspace.ID == selected {
			names.Domains = workspace.MachineDomains
		}
	}
	return names
}

// held is the last lookup: the account's own machines and each team's. The teams are replaced as a whole, never changed.
func (c *teamSharedMachines) held() (own []api.UserMachine, teams map[string][]api.UserMachine) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.own, c.last
}

// answers reports whether the last lookup succeeded and lists the selected workspace's machines: not those of a team whose
// company sign-in was due, so a switch into it after the sign-in reads them.
func (c *teamSharedMachines) answers(selected string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, known := c.last[selected]
	due := slices.ContainsFunc(c.workspaces, func(w clientapi.Workspace) bool { return w.ID == selected && w.NeedsSignIn() })
	return !c.stale && !due && (known || selected == personalWorkspace)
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
		if known[machine.ID] || !slices.Contains(machine.Permissions, privateAccessPermission) && !slices.Contains(machine.Permissions, exitNodePermission) {
			continue
		}
		known[machine.ID] = true
		machines = append(machines, machine)
	}
	return machines
}

// signInDue is a refusal that only waits for the team's company sign-in, or an API token's approval after one.
func signInDue(err error) bool {
	var refused *api.APIError
	return errors.As(err, &refused) && (refused.Code == api.TeamSSORequiredCode || refused.Code == api.TeamApprovalRequiredCode)
}

// teamLookup is one answer of listTeamSharedMachines.
type teamLookup struct {
	machines   map[string][]api.UserMachine // by team workspace
	workspaces []clientapi.Workspace
}

// listTeamSharedMachines lists each team's machines; without known workspaces it asks for those first.
func listTeamSharedMachines(ctx context.Context, scoped func(workspace string) (*api.Client, error), known []clientapi.Workspace) (teamLookup, error) {
	if known == nil {
		root, err := scoped("")
		if err != nil {
			return teamLookup{}, fmt.Errorf("list Paperboat workspaces: %w", err)
		}
		page, err := root.ListWorkspaces(ctx)
		if err != nil {
			return teamLookup{}, fmt.Errorf("list Paperboat workspaces: %w", err)
		}
		known = page.Items
	}
	var teams []string
	for _, workspace := range known {
		// A team whose company sign-in is due shows this account nothing, and must not hold up the other teams.
		if workspace.Kind == "team" && !workspace.NeedsSignIn() {
			teams = append(teams, workspace.ID)
		}
	}
	lookup := teamLookup{machines: make(map[string][]api.UserMachine, len(teams)), workspaces: known}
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
	for index, err := range failures {
		if signInDue(err) { // it ran out since the list above
			known, failures[index] = withoutSignIn(known, teams[index]), nil
		}
	}
	if err := errors.Join(failures...); err != nil {
		return teamLookup{}, err
	}
	lookup.workspaces = known
	for index, team := range teams {
		lookup.machines[team] = results[index]
	}
	for _, workspace := range known {
		if workspace.NeedsSignIn() {
			lookup.machines[workspace.ID] = nil // known, without machines
		}
	}
	return lookup, nil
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
