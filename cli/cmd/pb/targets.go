package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localwait"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/pinksaucepasta/paperboat/shared/sessionname"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
	"golang.org/x/term"
)

type environmentTarget struct {
	kind string
	id   string
	name string
}

const environmentUserMachine = "machine"

func selectEnvironment(ctx context.Context, client *api.Client, title string) (string, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("a machine is required in non-interactive use")
	}
	var machines []api.UserMachine
	load := func(loadCtx context.Context) error {
		var err error
		machines, err = client.ListUserMachines(loadCtx)
		return friendlyCommandError(err)
	}
	var err error
	if selector.ScreenActive() {
		err = selector.Loading(ctx, title, "Loading your machines", os.Stdin, os.Stderr, load)
	} else {
		err = load(ctx)
	}
	if err != nil {
		return "", err
	}
	machines = terminalHostMachines(machines)
	items := make([]selector.Item, 0, len(machines))
	for _, machine := range machines {
		if !machine.Capabilities.TerminalHost.Configured || !machine.Capabilities.TerminalHost.Observed || machine.PolicyOff("terminal") {
			continue
		}
		items = append(items, selector.Item{ID: machine.ID, Title: machine.Alias, Description: preferenceDetails(ctx, "machines", map[string]string{"status": machineStatusSummary(machine), "platform": machine.Platform, "id": machine.ID}), Search: "machine"})
	}
	if len(items) == 1 {
		return items[0].ID, nil
	}
	selected, err := selector.Choose(selector.Options{Context: ctx, Title: title, Subtitle: "Terminal-capable machines", Items: items, Empty: "No machine is online with its terminal on. Add one with pb machine add.", Stdin: os.Stdin, Output: os.Stderr})
	return selected.ID, err
}

func selectSession(ctx context.Context, client *api.Client, target environmentTarget, sessions []api.TerminalSession, title string) (api.TerminalSession, error) {
	items := make([]selector.Item, 0, len(sessions))
	byID := make(map[string]api.TerminalSession, len(sessions))
	for _, session := range sessions {
		attached := "no attachments"
		if session.AttachedCount != nil {
			attached = fmt.Sprintf("%d attached", *session.AttachedCount)
		}
		activity := "last active " + relativeTime(session.LastActiveAt)
		created := "created " + relativeTimestamp(session.CreatedAt)
		description := sessionIdentificationDetails(session, preferenceDetails(ctx, "sessions", map[string]string{"machine": target.name, "state": strings.Join([]string{session.State, attached, activity, created}, " · "), "id": session.ID}))
		items = append(items, selector.Item{ID: session.ID, Title: session.Name, Description: description, Search: target.name + " " + session.State + " " + sessionIdentificationSearch(session)})
		byID[session.ID] = session
	}
	refresh := func(refreshCtx context.Context) ([]selector.Item, error) {
		fresh, err := listTerminalSessionsForTarget(refreshCtx, client, target)
		if err != nil {
			return nil, err
		}
		updated := make([]selector.Item, 0, len(fresh))
		for _, entry := range fresh {
			if _, ok := byID[entry.ID]; !ok {
				continue
			}
			updated = append(updated, selector.Item{ID: entry.ID, Title: entry.Name, Description: sessionIdentificationDetails(entry, target.name+" · "+entry.State), Search: sessionIdentificationSearch(entry)})
		}
		return updated, nil
	}
	selected, err := selector.Choose(selector.Options{Context: ctx, Refresh: refresh, Title: title, Subtitle: target.name + "  ·  " + target.kind, Items: items, Empty: "No sessions on this machine. pb connect starts one.", Stdin: os.Stdin, Output: os.Stderr})
	return byID[selected.ID], err
}

// defaultEnvironmentFrom chooses the terminal machine to use when none was named, from machines
// the caller already fetched.
func defaultEnvironmentFrom(machines []api.UserMachine, rememberedID, workspace string) (string, error) {
	machines = terminalHostMachines(machines)
	if rememberedID = strings.TrimSpace(rememberedID); rememberedID != "" {
		for _, machine := range machines {
			if machine.ID == rememberedID {
				return rememberedID, nil
			}
		}
		return "", fmt.Errorf("last machine %q is not available in the selected %s workspace; choose a machine in this workspace or run `pb switch <workspace>`", rememberedID, workspaceDisplayName(workspace))
	}
	if len(machines) == 1 {
		return machines[0].ID, nil
	}
	if len(machines) == 0 {
		return "", errors.New("no terminal-capable machines are available; run `pb setup` or `pb machine add`")
	}
	choices := make([]string, 0, len(machines))
	for _, machine := range machines {
		choices = append(choices, fmt.Sprintf("%s (%s)", machine.Alias, machine.ID))
	}
	return "", fmt.Errorf("multiple machines are available: %s; choose one with `pb <machine>`", strings.Join(choices, ", "))
}

func defaultWorkspaceEnvironment(ctx context.Context, commandContext *command.Context, client *api.Client, cfg *config.Config) (string, error) {
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return "", friendlyCommandError(err)
	}
	return defaultWorkspaceEnvironmentFrom(commandContext, client, cfg, machines)
}

// defaultWorkspaceEnvironmentFrom is defaultWorkspaceEnvironment over machines already fetched, so a
// command that then resolves the chosen machine does not list them a second time.
func defaultWorkspaceEnvironmentFrom(commandContext *command.Context, client *api.Client, cfg *config.Config, machines []api.UserMachine) (string, error) {
	workspace := client.Workspace()
	if workspace == "" {
		var err error
		workspace, err = workspaceForCommandContext(commandContext)
		if err != nil {
			return "", err
		}
	}
	accountID, err := workspaceAccountID(cfg)
	if err != nil {
		return "", err
	}
	rememberedID := ""
	if accountID != "" {
		rememberedID, err = workspaceLastEnvironment(cfg, cfg.ServerURL, accountID, workspace)
		if err != nil {
			return "", err
		}
	}
	return defaultEnvironmentFrom(machines, rememberedID, workspace)
}

func resolveEnvironmentTarget(ctx context.Context, client *api.Client, requested string) (environmentTarget, error) {
	machine, err := resolveUserMachine(ctx, client, requested)
	if err != nil {
		return environmentTarget{}, err
	}
	return environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}, nil
}

func resolveTerminalEnvironmentTarget(ctx context.Context, client *api.Client, requested string) (environmentTarget, error) {
	machine, err := resolveUserMachine(ctx, client, requested)
	if err != nil {
		return environmentTarget{}, err
	}
	if err := terminalHostError(machine); err != nil {
		return environmentTarget{}, err
	}
	return environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}, nil
}

// resolveTerminalTargetOrDefault names the terminal machine a command works on: the one requested, or
// the default for the workspace, using a single listing of the account's machines for both steps.
func resolveTerminalTargetOrDefault(ctx context.Context, commandContext *command.Context, client *api.Client, cfg *config.Config, requested string) (environmentTarget, error) {
	machines, err := client.ListUserMachines(ctx)
	if err != nil {
		return environmentTarget{}, friendlyCommandError(err)
	}
	if requested == "" {
		if requested, err = defaultWorkspaceEnvironmentFrom(commandContext, client, cfg, machines); err != nil {
			return environmentTarget{}, err
		}
	}
	machine, err := resolveUserMachineIn(machines, bareMachineName(ctx, client, requested))
	if machine, err = phoneIfNotFound(ctx, client, requested, machine, err); err != nil {
		return environmentTarget{}, err
	}
	if machine.Phone != nil {
		return environmentTarget{}, api.PhoneRefusal(machine)
	}
	if err := terminalHostError(machine); err != nil {
		return environmentTarget{}, err
	}
	return environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}, nil
}

func terminalHostMachines(machines []api.UserMachine) []api.UserMachine {
	eligible := make([]api.UserMachine, 0, len(machines))
	for _, machine := range machines {
		if terminalHostError(machine) == nil {
			eligible = append(eligible, machine)
		}
	}
	return eligible
}

func terminalHostError(machine api.UserMachine) error {
	if !machine.Capabilities.TerminalHost.Configured {
		return &api.APIError{Code: "machine_capability_unavailable", Message: "This machine is not configured to host terminals."}
	}
	if machine.PolicyOff("terminal") {
		return &api.APIError{Code: "machine_capability_unavailable", Message: "The access policy gives you no terminal on this machine; see pb policy explain."}
	}
	if !machine.Online || !machine.Capabilities.TerminalHost.Observed {
		return &api.APIError{Code: "machine_offline", Message: "This terminal host is offline.", Machine: machine.Alias}
	}
	return nil
}

func listTerminalSessionsForTarget(ctx context.Context, client *api.Client, target environmentTarget) ([]api.TerminalSession, error) {
	sessions, err := listStoredTerminalSessionsForTarget(ctx, client, target)
	if err == nil {
		describeSessions(ctx, client, sessions)
	}
	return sessions, err
}

// listStoredTerminalSessionsForTarget lists a machine's sessions without asking the machine what they show: for callers
// that match names or states.
func listStoredTerminalSessionsForTarget(ctx context.Context, client *api.Client, target environmentTarget) ([]api.TerminalSession, error) {
	sessions, err := client.ListUserMachineTerminalSessions(ctx, target.id)
	return sessions, api.ForMachine(err, target.name)
}

func renameTerminalSessionForTarget(ctx context.Context, client *api.Client, target environmentTarget, sessionID, name string) (api.TerminalSession, error) {
	session, err := client.RenameUserMachineTerminalSession(ctx, target.id, sessionID, name)
	return session, api.ForMachine(err, target.name)
}

func closeTerminalSessionForTarget(ctx context.Context, client *api.Client, target environmentTarget, sessionID string) (api.TerminalSessionCloseResult, error) {
	result, err := client.CloseUserMachineTerminalSession(ctx, target.id, sessionID)
	return result, api.ForMachine(err, target.name)
}

func deleteTerminalSessionForTarget(ctx context.Context, client *api.Client, target environmentTarget, sessionID string) error {
	return api.ForMachine(client.DeleteUserMachineTerminalSession(ctx, target.id, sessionID), target.name)
}

// resolveEnvironmentTargetWithMachine resolves like resolveEnvironmentTarget but
// also returns the machine catalog entry for machine targets so callers can
// reuse it without a second listing round trip. The daemon's warm inventory
// snapshot is consulted first: a machine it already tracks needs no catalog
// listing at all, and the server revalidates the machine on every session
// create and connection descriptor anyway.
func resolveEnvironmentTargetWithMachine(ctx context.Context, client *api.Client, requested string) (environmentTarget, api.UserMachine, error) {
	if machine, ok := resolveWarmUserMachine(ctx, requested); ok && machine.InstallationGeneration > 0 {
		return environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}, machine, nil
	}
	machine, err := resolveUserMachine(ctx, client, requested)
	if err != nil {
		return environmentTarget{}, api.UserMachine{}, err
	}
	return environmentTarget{kind: environmentUserMachine, id: machine.ID, name: machine.Alias}, machine, nil
}

// resolveUserMachine finds the computer a person named. A phone's name is refused in plain words.
func resolveUserMachine(ctx context.Context, client *api.Client, requested string) (api.UserMachine, error) {
	machine, err := resolveMachineOrPhone(ctx, client, requested)
	if err == nil && machine.Phone != nil {
		return api.UserMachine{}, api.PhoneRefusal(machine)
	}
	return machine, err
}

// resolveMachineOrPhone is resolveUserMachine for a command a phone takes too. A computer goes before a phone of the
// same name, so a phone's name never takes a command away from a computer.
func resolveMachineOrPhone(ctx context.Context, client *api.Client, requested string) (api.UserMachine, error) {
	requested = bareMachineName(ctx, client, requested)
	// The server filters by a case-insensitive substring of name and ID, so a machine named or
	// identified exactly by requested is always in this page; the account is not listed in full
	// (audit A2: ~50 serial pages at 10,000 machines).
	workspaces, end := askWorkspaces(ctx, client, requested)
	defer end()
	machines, err := client.ListUserMachinesFiltered(ctx, url.Values{"q": {requested}})
	if err != nil {
		return api.UserMachine{}, err
	}
	machine, err := resolveUserMachineIn(machines, requested)
	if err != nil {
		machine, err = resolveInOtherWorkspaces(ctx, client, requested, workspaces, err)
	}
	return phoneIfNotFound(ctx, client, requested, machine, err)
}

// phoneIfNotFound answers with the account's phone of that name or id when no computer has it.
func phoneIfNotFound(ctx context.Context, client *api.Client, requested string, machine api.UserMachine, err error) (api.UserMachine, error) {
	if !errors.Is(err, resolver.ErrMachineNotFound) {
		return machine, err
	}
	phone, phoneErr := client.FindPhone(ctx, requested)
	if api.IsPhoneRefusal(phoneErr) {
		return api.UserMachine{}, phoneErr // two phones have the name
	}
	if phone == nil {
		return api.UserMachine{}, err
	}
	return *phone, nil
}

// namesHere are the endings machine names work under on this computer, from the daemon's snapshot; the zero value without one.
func namesHere(ctx context.Context) sshnames.Endings {
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil {
		return sshnames.Endings{}
	}
	return snapshot.SSHNames()
}

// namesHereOr is namesHere, or the endings the server publishes when no daemon answers.
func namesHereOr(ctx context.Context, client *api.Client) sshnames.Endings {
	names := namesHere(ctx)
	if names.Canonical() == "" && client != nil {
		names, _ = managedSSHNames(ctx, client)
	}
	return names
}

// bareMachineName takes a managed SSH ending off a machine's full name (homelab.<ending>), so every command takes the name
// ssh takes. Only a dotted value costs a lookup: the daemon's snapshot, else the server when client is set.
func bareMachineName(ctx context.Context, client *api.Client, requested string) string {
	if !strings.Contains(requested, ".") {
		return requested
	}
	names := namesHereOr(ctx, client)
	if name, ok := names.Cut(requested); ok {
		return name
	}
	return requested
}

// resolveUserMachineIn finds the one machine a user named, by ID or by name, among machines already fetched.
func resolveUserMachineIn(machines []api.UserMachine, requested string) (api.UserMachine, error) {
	for _, machine := range machines {
		if machine.ID == requested {
			return machine, nil
		}
	}
	var matches []api.UserMachine
	for _, machine := range machines {
		if strings.EqualFold(machine.Alias, requested) {
			matches = append(matches, machine)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, machine := range matches {
			ids = append(ids, machine.ID)
		}
		return api.UserMachine{}, fmt.Errorf("%w: %q matches machine IDs %s; use an exact ID", resolver.ErrMachineAmbiguous, requested, strings.Join(ids, ", "))
	}
	missing := &unknownMachineError{requested: requested}
	for _, machine := range machines {
		name, typed := strings.ToLower(machine.Alias), strings.ToLower(requested)
		if len(missing.similar) < 3 && len(typed) > 2 && (strings.Contains(name, typed) || strings.Contains(typed, name) || editDistance(name, typed) <= 2) {
			missing.similar = append(missing.similar, machine.Alias)
		}
	}
	return api.UserMachine{}, missing
}

// unknownMachineError is a name no machine has. similar are up to three whose name contains it, is part of it or is at most two typing mistakes away.
type unknownMachineError struct {
	requested string
	similar   []string
}

func (e *unknownMachineError) Error() string {
	return fmt.Sprintf("%v: %q", resolver.ErrMachineNotFound, e.requested)
}
func (e *unknownMachineError) Unwrap() error { return resolver.ErrMachineNotFound }

// unknownMachineMessage is what a person reads when no machine has the name they typed.
func unknownMachineMessage(err error) string {
	var missing *unknownMachineError
	if errors.As(err, &missing) && missing.requested != "" {
		if len(missing.similar) > 0 {
			return "No machine is called " + missing.requested + ". Did you mean " + strings.Join(missing.similar, " or ") + "?"
		}
		return "No machine is called " + missing.requested + ". Run `pb machine list` to see your machines."
	}
	return "No machine has that name or ID. Run `pb machine list` to see your machines."
}

// workspaceSnapshotMachines selects the daemon snapshot's machines that belong to the
// invocation's workspace. It reports false when only the server can answer: another workspace's
// membership is not in the snapshot, while the personal workspace is the account's own personal
// machines, which the snapshot does carry.
func workspaceSnapshotMachines(ctx context.Context, machines []localapi.MachineStatus) ([]localapi.MachineStatus, bool) {
	selected, scoped := workspaceFromContext(ctx)
	if !scoped {
		return machines, true
	}
	account, ok := ctx.Value(personalWorkspaceAccountKey{}).(string)
	if selected != "personal" || !ok || account == "" {
		return nil, false
	}
	personal := make([]localapi.MachineStatus, 0, len(machines))
	for _, machine := range machines {
		if machine.Ownership == "personal" && machine.OwnerAccount == account {
			personal = append(personal, machine)
		}
	}
	return personal, true
}

// resolveMachineWarmFirst resolves a machine from the daemon's warm snapshot and lists the
// account's machines on the server only when the snapshot cannot answer.
func resolveMachineWarmFirst(ctx context.Context, requested string, server func() (*api.Client, error)) (api.UserMachine, error) {
	if machine, ok := resolveWarmUserMachine(ctx, requested); ok {
		return machine, nil
	}
	client, err := server()
	if err != nil {
		return api.UserMachine{}, err
	}
	return resolveUserMachine(ctx, client, requested)
}

func resolveWarmUserMachine(ctx context.Context, requested string) (api.UserMachine, bool) {
	return warmUserMachine(ctx, requested, false)
}

// warmUserMachine resolves from the daemon's snapshot. During a control-plane outage anyState also takes a machine
// the snapshot last saw offline: the server cannot be asked, and an exec is admitted by the host's own rules.
func warmUserMachine(ctx context.Context, requested string, anyState bool) (api.UserMachine, bool) {
	if _, local := workspaceSnapshotMachines(ctx, nil); !local {
		return api.UserMachine{}, false
	}
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	if err != nil {
		return api.UserMachine{}, false
	}
	candidates, _ := workspaceSnapshotMachines(ctx, snapshot.Machines)
	status, err := localwait.ResolveMachine(candidates, bareMachineName(ctx, nil, requested))
	// Only a machine the snapshot sees ready is taken from it. Presence in the snapshot can lag (a just-paired
	// peer stays cached offline until the daemon's next refresh), so anything else is resolved on the server:
	// a cached "offline" never refuses a command.
	if err != nil || !status.Eligible || status.Generation == 0 || (status.RuntimeState != "ready" && !anyState) {
		return api.UserMachine{}, false
	}
	return api.UserMachine{ID: status.ID, OwnerAccount: status.OwnerAccount, OwnerTeamID: status.OwnerTeamID, EnvironmentID: status.EnvironmentID, WorkspaceRoot: status.WorkspaceRoot, Alias: status.Alias, Platform: status.Platform, State: "ready", Online: true, InstallationGeneration: int64(status.Generation), SSHUser: status.SSHUser, SSHPort: status.SSHPort, SSHHostKeys: status.SSHHostKeys}, true
}

// controlPlaneProbeTimeout bounds the health request that decides whether a new terminal asks Paperboat at all.
// It outlasts the 5 s a resolver waits for a dead first DNS server; a network that drops packets silently waits as long.
const controlPlaneProbeTimeout = 8 * time.Second

// daemonReportsControlPlaneUnavailable is the daemon's own health: its last refresh could not reach Paperboat.
func daemonReportsControlPlaneUnavailable(ctx context.Context) bool {
	snapshot, err := hostDependenciesOf(ctx).warmSnapshot(ctx)
	return err == nil && len(snapshot.Health) == 1 && snapshot.Health[0].Code == "control_plane_unavailable"
}

// controlPlaneProbe asks, beside the work that needs the control plane, whether Paperboat answers at all. Its verdict
// is read without waiting (Down), so a healthy control plane costs the command no health round trip.
type controlPlaneProbe struct {
	done chan struct{}
	down bool // valid once done is closed
}

// startControlPlaneProbe takes the daemon's own report at once and checks the server's health in the background.
func startControlPlaneProbe(ctx context.Context, serverURL string) *controlPlaneProbe {
	p := &controlPlaneProbe{done: make(chan struct{}), down: daemonReportsControlPlaneUnavailable(ctx)}
	if p.down {
		close(p.done)
		return p
	}
	go func() {
		defer close(p.done)
		p.down = !api.ControlPlaneReachable(ctx, serverURL, controlPlaneProbeTimeout)
	}()
	return p
}

// Down reports a finished probe's verdict; a probe still running says false.
func (p *controlPlaneProbe) Down() bool {
	select {
	case <-p.done:
		return p.down
	default:
		return false
	}
}

// credential is auth.Credential, except that a probe finding Paperboat down ends the wait: an expired token's refresh
// would hold the command for the request timeout, and a terminal opens offline without it.
func (p *controlPlaneProbe) credential(auth config.AuthSource) (config.Credential, error) {
	type result struct {
		cred config.Credential
		err  error
	}
	got := make(chan result, 1)
	go func() {
		cred, err := auth.Credential()
		got <- result{cred, err}
	}()
	select {
	case r := <-got:
		return r.cred, r.err
	case <-p.done:
		if p.down {
			return config.Credential{}, nil
		}
		r := <-got
		return r.cred, r.err
	}
}

// resolveWhileProbing resolves beside the health probe. A probe that finds Paperboat down cuts the request short and
// resolves again from the host's own rules, instead of holding the terminal for the request timeout.
func resolveWhileProbing(ctx context.Context, r resolver.MachineResolver, request resolver.ConnectRequest, probe *controlPlaneProbe) (resolver.ConnectInfo, error) {
	offline := func() (resolver.ConnectInfo, error) {
		request.ControlPlaneUnavailable, request.Credential = true, config.Credential{}
		return r.Resolve(ctx, request)
	}
	if probe.Down() {
		return offline()
	}
	attempt, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-probe.done:
			if probe.down {
				cancel()
			}
		case <-attempt.Done():
		}
	}()
	info, err := r.Resolve(attempt, request)
	if err != nil && ctx.Err() == nil && probe.Down() {
		return offline()
	}
	return info, err
}

func resolveTerminalSession(ctx context.Context, client *api.Client, target environmentTarget, ref string) (api.TerminalSession, error) {
	sessions, err := listStoredTerminalSessionsForTarget(ctx, client, target)
	if err != nil {
		return api.TerminalSession{}, friendlyCommandError(err)
	}
	for _, s := range sessions {
		if s.ID == ref || strings.EqualFold(s.Name, ref) {
			return s, nil
		}
	}
	var suggestions []string
	for _, s := range sessions {
		if strings.HasPrefix(strings.ToLower(s.Name), strings.ToLower(ref)) || editDistance(strings.ToLower(s.Name), strings.ToLower(ref)) <= 2 {
			suggestions = append(suggestions, s.Name)
			if len(suggestions) == 3 {
				break
			}
		}
	}
	message := fmt.Sprintf("terminal session %q was not found in the sessions Paperboat lists for this machine", ref)
	if resolver.IsOfflineTerminalSessionID(ref) {
		message += "; it was opened without Paperboat and is not registered yet (the next `pb connect --session " + ref + "` while Paperboat answers registers it)"
	}
	if len(suggestions) > 0 {
		message += "; did you mean " + strings.Join(suggestions, ", ") + "?"
	}
	message += "; list them with `pb session list`, or create one with `pb <machine> new`"
	return api.TerminalSession{}, localArgumentError(message)
}

var automaticSessionNamePattern = lazyre.New(`^shell-[0-9]+$`)

func validateSessionNameOptional(name string) error {
	if name == "" {
		return nil
	}
	return validateSessionName(name)
}

func validateSessionName(name string) error {
	if automaticSessionNamePattern.MatchString(name) || sessionname.Validate(name) != nil {
		return localArgumentError("session names are 1-64 characters without control characters or surrounding spaces; default and shell-N are reserved")
	}
	return nil
}

// Presentation belongs to the invocation owner; forwarding keeps typed
// status, attempt ownership and support references intact.
func friendlyCommandError(err error) error { return err }

func machineSessionIdentificationItem(ctx context.Context, entry machineSession, favorites favoriteSet) selector.Item {
	state := entry.session.State
	if count := entry.session.AttachedCount; count != nil && *count > 0 { // nil: the machine was not asked
		state += fmt.Sprintf(" · %d attached", *count)
	}
	details := preferenceDetails(ctx, "sessions", map[string]string{"machine": entry.target.name, "state": state + " · " + relativeTime(entry.session.LastActiveAt), "id": entry.session.ID})
	return selector.Item{ID: entry.target.id + ":" + entry.session.ID, Title: entry.session.Name, Description: sessionIdentificationDetails(entry.session, details), Search: entry.target.name + " " + sessionIdentificationSearch(entry.session) + " favorite starred", Favorite: favorites.IsFavorite("session", machineSessionFavoriteID(entry))}
}
