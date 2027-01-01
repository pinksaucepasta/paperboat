package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/spf13/cobra"
)

// configuredSSHTargetPort is the SSH target port `pb config set ssh-target-port` stored in this
// machine's registration. It reports false on a machine that was never enrolled; it never creates
// any state.
func configuredSSHTargetPort() (uint16, bool) {
	stateRoot := statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
	if stateRoot == "" {
		var err error
		if stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv); err != nil {
			return 0, false
		}
	}
	if info, err := os.Stat(stateRoot); err != nil || !info.IsDir() {
		return 0, false
	}
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		return 0, false
	}
	registration, err := store.Registration()
	if err != nil || registration.SSHPort == 0 {
		return 0, false
	}
	return registration.SSHPort, true
}

func configSetSSHTargetPort(c *command.Context, port uint16) error {
	stateRoot := statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
	var err error
	if stateRoot == "" {
		stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			return err
		}
	}
	store, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		return err
	}
	registration, err := store.Registration()
	if err != nil || registration.InstallationGeneration < 1 {
		return commandPreparationFailure{step: prepareMachineRegistration, cause: err}
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	generation := uint64(registration.InstallationGeneration)
	current, err := client.ManagedSSHTarget(c.Context, registration.MachineID, generation)
	if err != nil {
		return err
	}
	if current.Port != port {
		if _, err := client.UpdateManagedSSHTargetPort(c.Context, registration.MachineID, generation, current.ReconciliationVersion, port, newIdempotencyKey()); err != nil {
			return err
		}
	}
	registration.SSHPort = port
	registration.UpdatedAt = time.Now().UTC()
	if err := store.SaveRegistration(registration); err != nil {
		return err
	}
	// The running service follows a saved port within seconds, once an SSH server answers there (managedSSHService).
	_, probeErr := managedssh.ProbeLoopbackSSH(c.Context, port, 3*time.Second)
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"key": "ssh-target-port", "port": port, "updated": true, "port_answering": probeErr == nil})
	}
	fmt.Fprintf(c.Writer, "SSH target port set to %d\n", port)
	switch {
	case probeErr != nil:
		fmt.Fprintf(c.Writer, "Not in use yet: no SSH server answers on port %d of this machine. Start it there; Paperboat then switches by itself.\n", port)
	case runtime.GOOS == "windows":
		fmt.Fprintln(c.Writer, "Run `pb daemon restart` to use it.")
	default:
		fmt.Fprintln(c.Writer, "The Paperboat service switches to it within a few seconds.")
	}
	return nil
}

func configUnassign(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	target, err := resolveEnvironmentTarget(c.Context, client, c.Args().First())
	if err != nil {
		return err
	}
	machineID := target.id
	assignment, err := client.ConfigAssignment(c.Context, machineID)
	if err != nil {
		return friendlyCommandError(err)
	}
	if err := confirmContextMutation(c, fmt.Sprintf("config-unassign:%s:%d", target.id, assignment.Version), fmt.Sprintf("Remove the config repository assignment from %s (%s)? The repository and its content will remain.", target.name, target.id)); err != nil {
		return err
	}
	if err := configServiceManager(c.Context, machineID, false); err != nil {
		return err
	}
	if err := client.UnassignConfig(c.Context, machineID, assignment.Version); err != nil {
		repairErr := configServiceManager(c.Context, machineID, true)
		return errors.Join(friendlyCommandError(err), repairErr)
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "environment": map[string]string{"id": target.id, "kind": target.kind, "alias": target.name}, "state": "unassigned", "outcome": "confirmed"})
	}
	fmt.Fprintf(c.Writer, "Removed config assignment from %s.\n", target.name)
	return nil
}

func configApproveRevision(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	target, err := resolveEnvironmentTarget(c.Context, client, c.Args().First())
	if err != nil {
		return err
	}
	status, err := client.ConfigSyncStatus(c.Context)
	if err != nil {
		return friendlyCommandError(err)
	}
	items, err := selectConfigEnvironments(status.Environments, target.id)
	if err != nil || len(items) != 1 {
		return errors.Join(configSyncRefusal(target.name+" does not sync configuration. Run `pb config sync apply` on it first."), err)
	}
	item := items[0]
	if item.RemoteRevision == "" || item.AssignmentVersion < 1 {
		return configSyncRefusal("No configuration revision of " + target.name + " is waiting for approval.")
	}
	if len(item.Review) > 0 && !c.Bool("json") {
		fmt.Fprintf(c.Writer, "Revision %s changes:\n", item.RemoteRevision)
		for _, change := range item.Review {
			fmt.Fprintf(c.Writer, "  %s  %s\n", change.Reason, change.Path)
		}
	}
	approved, err := client.ApproveConfigPullRevision(c.Context, target.id, item.RemoteRevision, item.AssignmentVersion)
	if err != nil {
		return friendlyCommandError(err)
	}
	if c.Bool("json") {
		return writeCLIJSON(c.Writer, map[string]any{"environment": map[string]string{"id": target.id, "kind": target.kind, "alias": target.name}, "revision": item.RemoteRevision, "assignment": approved})
	}
	fmt.Fprintf(c.Writer, "Approved configuration revision %s for %s (assignment version %d).\n", item.RemoteRevision, target.name, approved.Version)
	return nil
}

// configServiceManager installs or removes this machine's config sync worker; a variable so tests can
// observe the order configUnassign removes and (on server failure) reinstalls it.
var configServiceManager = manageConfigService

// manageConfigService installs or removes this machine's config sync worker. A failure names this step.
func manageConfigService(ctx context.Context, machineID string, install bool) error {
	err := changeConfigService(ctx, machineID, install)
	if err == nil || ctx.Err() != nil {
		return err
	}
	return commandPreparationFailure{step: prepareConfigService, cause: err}
}

func changeConfigService(ctx context.Context, machineID string, install bool) error {
	stateRoot := statedir.UserOverride("PAPERBOAT_RUNTIME_STATE_ROOT")
	var err error
	if stateRoot == "" {
		stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(stateRoot, "machine-registration.json")); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	identityStore, err := identity.Open(identity.Config{StateRoot: stateRoot})
	if err != nil {
		return err
	}
	registration, err := identityStore.Registration()
	if err != nil {
		return err
	}
	if registration.MachineID != machineID {
		return nil
	}
	// Config sync runs inside the host child that paperboatd supervises: turning it on needs only that service.
	if !install {
		return nil
	}
	return requireInstalled()
}

func configStatus(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	status, err := client.ConfigSyncStatus(c.Context)
	if err != nil {
		return friendlyCommandError(err)
	}
	items, err := selectConfigEnvironments(status.Environments, c.Args().First())
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "state": status.State, "environments": items})
	}
	if len(items) == 0 {
		fmt.Fprintln(c.Writer, "No configuration assignments are reporting status.")
		return nil
	}
	for _, item := range items {
		name := item.Alias
		if name == "" {
			name = item.EnvironmentID
		}
		fmt.Fprintf(c.Writer, "%s: %s, %s, manifest %s, %d managed, %d pending clean\n",
			name, item.State, strings.ReplaceAll(item.Mode, "_", "-"), item.ManifestHealth,
			item.ManagedPathCount, item.PendingCleanPathCount)
		for _, line := range append(configSkippedLines(item), configConflictLines(item)...) {
			fmt.Fprintln(c.Writer, line)
		}
		if request := item.TeamRequest; request != nil && request.Replaces != nil {
			from, to := configSyncNames(*request.Replaces, request.RepositoryName, request.Branch)
			fmt.Fprintf(c.Writer, "  Team %s wants to sync its config here from %s instead of %s. Run `pb config sync apply` on this machine to switch, or decline in the console.\n", request.TeamName, to, from)
			continue
		}
		if request := item.TeamRequest; request != nil {
			fmt.Fprintf(c.Writer, "  Team %s wants to sync its config here from %s. Run `pb config sync apply` on this machine to accept, or `pb config unassign %s` to decline.\n", request.TeamName, request.RepositoryName, name)
			continue
		}
		if item.TeamFailure != "" {
			fmt.Fprintf(c.Writer, "  The team's config sync did not start: %s\n", item.TeamFailure)
		}
		switch item.ErrorCode {
		case "review_required":
			fmt.Fprintf(c.Writer, "  Waiting for your yes: the repository has changes to %s. Run `pb config approve %s` to take them.\n", configReviewPaths(item.Review), name)
		case "configuration_changed":
			fmt.Fprintln(c.Writer, "  Waiting for your yes: the config sync files changed. Run `pb config sync apply` on this machine to approve them.")
		case "configuration_invalid":
			fmt.Fprintln(c.Writer, "  Fix this machine's config-sync.jsonc file, then run pb config sync validate and pb config sync apply.")
		case "too_many_files":
			fmt.Fprintln(c.Writer, "  The synced folders hold too many files (at most 20,000). Leave some out with \"exclude\" in the config sync file, then run pb config sync apply.")
		case "repository_not_allowed":
			fmt.Fprintln(c.Writer, "  The team's access policy does not let this machine use this repository. Run pb config sync apply on it.")
		case "repository_unreachable":
			fmt.Fprintln(c.Writer, "  The repository is gone, or GitHub no longer gives Paperboat access to it. Reconnect GitHub in the console, or choose another repository with `pb config sync apply --repository <repository>`.")
		}
	}
	return nil
}

// configReviewPaths names the first files that wait for approval.
func configReviewPaths(review []api.ConfigSyncPathSummary) string {
	if len(review) == 0 {
		return "its files"
	}
	paths := make([]string, 0, 3)
	for _, item := range review[:min(len(review), 3)] {
		paths = append(paths, item.Path)
	}
	text := strings.Join(paths, ", ")
	if more := len(review) - len(paths); more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

// configSkippedLines names each file the machine left out of the sync and why (a link, an unsafe file, a name clash), and each one
// the repository replaced ("on_conflict": "repository_wins").
func configSkippedLines(item api.ConfigSyncEnvironmentState) []string {
	lines := make([]string, 0, len(item.Skipped))
	for _, skipped := range item.Skipped {
		if skipped.Reason == "repository_won" {
			lines = append(lines, fmt.Sprintf("  replaced %s: the repository's version won; the machine's own is kept there at %s", skipped.Path, skipped.Detail))
			continue
		}
		reason := strings.ReplaceAll(skipped.Reason, "_", " ")
		if skipped.Reason == "owned_by_other_user" && skipped.Detail != "" {
			reason = "owned by " + skipped.Detail + ", not you, Administrators or SYSTEM"
		}
		switch skipped.Reason {
		case "max_file_bytes":
			reason = "too large to sync (" + skipped.Detail + " per file); leave it out with \"exclude\", or make it smaller"
		case "max_batch_bytes":
			reason = "too much to sync (" + skipped.Detail + " in all); leave large files out with \"exclude\""
		}
		lines = append(lines, fmt.Sprintf("  skipped %s: %s", skipped.Path, reason))
	}
	return lines
}

// configConflictLines names each file whose two sides differ and the commands that settle it: sync never overwrites either side.
func configConflictLines(item api.ConfigSyncEnvironmentState) []string {
	name := item.Alias
	if name == "" {
		name = item.EnvironmentID
	}
	lines := make([]string, 0, len(item.Conflicts))
	for _, conflict := range item.Conflicts {
		lines = append(lines, fmt.Sprintf("  conflict %s: %s; edit the file on the machine if needed, then keep one with `pb config conflict resolve %s %s --keep machine` or `--keep repository`",
			conflict.Path, strings.ReplaceAll(conflict.Reason, "_", " "), name, conflict.Path))
	}
	return lines
}

func configConflictCobraCommand() *cobra.Command {
	root := &cobra.Command{Use: "conflict", Short: "Inspect and resolve configuration conflicts"}
	list := &cobra.Command{Use: "list [machine]", Short: "List current path conflicts", Args: commandArgs(cobra.MaximumNArgs(1)), RunE: actionRun(configConflictList)}
	list.Flags().Bool("json", false, "print JSON")
	show := &cobra.Command{Use: "show <machine> <path>", Short: "Show a current path conflict", Args: commandArgs(cobra.ExactArgs(2)), RunE: actionRun(configConflictShow)}
	show.Flags().Bool("json", false, "print JSON")
	resolve := &cobra.Command{Use: "resolve <machine> <path>", Short: "Choose the machine or repository version", Args: commandArgs(cobra.ExactArgs(2)), RunE: actionRun(configConflictResolve)}
	resolve.Flags().String("keep", "", "version to keep: machine or repository")
	resolve.Flags().Bool("json", false, "print JSON")
	root.AddCommand(list, show, resolve)
	return root
}

func configForceCobraCommand() *cobra.Command {
	command := &cobra.Command{
		Use: "force <pull|push> <machine> [path]", Short: "Force a scoped configuration direction",
		Args: commandArgs(cobra.RangeArgs(2, 3)), RunE: actionRun(configForce),
	}
	addYesFlag(command)
	command.Flags().Bool("json", false, "print JSON")
	return command
}

func configConflictList(c *command.Context) error {
	status, items, err := loadSelectedConfigStatus(c, c.Args().First())
	if err != nil {
		return err
	}
	type listedConflict struct {
		EnvironmentID   string                    `json:"environment_id"`
		EnvironmentName string                    `json:"environment_name"`
		Conflict        api.ConfigSyncPathSummary `json:"conflict"`
	}
	conflicts := make([]listedConflict, 0)
	for _, item := range items {
		for _, conflict := range item.Conflicts {
			conflicts = append(conflicts, listedConflict{item.EnvironmentID, item.Alias, conflict})
		}
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "state": status.State, "conflicts": conflicts})
	}
	if len(conflicts) == 0 {
		fmt.Fprintln(c.Writer, "No configuration conflicts.")
		return nil
	}
	for _, item := range conflicts {
		name := item.EnvironmentName
		if name == "" {
			name = item.EnvironmentID
		}
		fmt.Fprintf(c.Writer, "%s\t%s\t%s\n", name, item.Conflict.Path, strings.ReplaceAll(item.Conflict.Reason, "_", " "))
	}
	return nil
}

func configConflictShow(c *command.Context) error {
	_, items, err := loadSelectedConfigStatus(c, c.Args().First())
	if err != nil {
		return err
	}
	conflict, err := findConfigConflict(items[0], c.Args().Get(1))
	if err != nil {
		return err
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "environment": items[0], "conflict": conflict})
	}
	fmt.Fprintf(c.Writer, "%s on %s\nReason: %s\nChoices: keep this machine's version or use repository version.\n",
		conflict.Path, items[0].Alias, strings.ReplaceAll(conflict.Reason, "_", " "))
	return nil
}

// conflictResolveAttempts bounds how many times a resolve re-reads status and retries after the server
// reports the conflict revision stale. The file can change right after an edit (the daemon re-reports the
// conflict with a new revision ~200 ms later), so one stale answer is normal.
const conflictResolveAttempts = 3

// configConflictClient is the part of the API client a conflict resolve uses; tests substitute a fake.
type configConflictClient interface {
	ConfigSyncStatus(ctx context.Context) (api.ConfigSyncStatus, error)
	ResolveConfigConflict(ctx context.Context, machineID string, request api.ConfigConflictRequest) (api.ConfigOperation, error)
}

type conflictResolveResult struct {
	operation       api.ConfigOperation
	alias           string
	alreadyResolved bool
}

// resolveConfigConflict requests the resolution. When the server answers conflict_resolution_stale it
// re-reads status and retries with the fresh revision; a path that is no longer conflicted counts as
// already resolved, and running out of attempts says to run the command again.
func resolveConfigConflict(ctx context.Context, client configConflictClient, environment, path, action string) (conflictResolveResult, error) {
	for attempt := 1; ; attempt++ {
		status, err := client.ConfigSyncStatus(ctx)
		if err != nil {
			return conflictResolveResult{}, friendlyCommandError(err)
		}
		items, err := selectConfigEnvironments(status.Environments, environment)
		if err != nil {
			return conflictResolveResult{}, err
		}
		conflict, err := findConfigConflict(items[0], path)
		if err != nil {
			if attempt == 1 {
				return conflictResolveResult{}, err
			}
			return conflictResolveResult{alias: items[0].Alias, alreadyResolved: true}, nil
		}
		operation, err := client.ResolveConfigConflict(ctx, items[0].EnvironmentID, api.ConfigConflictRequest{
			Path: conflict.Path, ConflictRevision: conflict.Revision, ExpectedRemoteRevision: items[0].RemoteRevision,
			ExpectedAssignmentVersion: items[0].AssignmentVersion, Action: action,
		})
		if err == nil {
			return conflictResolveResult{operation: operation, alias: items[0].Alias}, nil
		}
		var apiErr *api.APIError
		if !errors.As(err, &apiErr) || apiErr.Code != "conflict_resolution_stale" {
			return conflictResolveResult{}, friendlyCommandError(err)
		}
		if attempt >= conflictResolveAttempts {
			return conflictResolveResult{}, configSyncRefusal(fmt.Sprintf("%s: the file changed while resolving; run the command again.", path))
		}
		select {
		case <-ctx.Done():
			return conflictResolveResult{}, ctx.Err()
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		}
	}
}

func configConflictResolve(c *command.Context) error {
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	action := ""
	switch strings.ToLower(strings.TrimSpace(c.String("keep"))) {
	case "machine", "local":
		action = "keep_local"
	case "repository", "remote":
		action = "keep_remote"
	default:
		return localArgumentError("config conflict resolve --keep must be machine or repository")
	}
	result, err := resolveConfigConflict(c.Context, client, c.Args().First(), c.Args().Get(1), action)
	if err != nil {
		return err
	}
	if result.alreadyResolved {
		if c.Bool("json") {
			return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "path": c.Args().Get(1), "outcome": "already_resolved"})
		}
		fmt.Fprintf(c.Writer, "%s on %s is already resolved; nothing was queued.\n", c.Args().Get(1), result.alias)
		return nil
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "operation": result.operation, "outcome": "queued"})
	}
	fmt.Fprintf(c.Writer, "Queued %s for %s on %s.\n", strings.ReplaceAll(action, "_", " "), c.Args().Get(1), result.alias)
	return nil
}

func configForce(c *command.Context) error {
	direction := strings.ToLower(strings.TrimSpace(c.Args().First()))
	if direction != "pull" && direction != "push" {
		return localArgumentError("config force direction must be pull or push")
	}
	client, err := backendClient(c)
	if err != nil {
		return err
	}
	status, err := client.ConfigSyncStatus(c.Context)
	if err != nil {
		return friendlyCommandError(err)
	}
	items, err := selectConfigEnvironments(status.Environments, c.Args().Get(1))
	if err != nil {
		return err
	}
	item := items[0]
	// A machine that has just restarted has not reported the repository's revision yet; the server would answer an
	// invalid request ("force_confirmation_required") that names neither the cause nor the way out.
	if item.RemoteRevision == "" || item.AssignmentVersion < 1 {
		return configSyncRefusal(fmt.Sprintf("%s has not reported its repository's revision yet, so nothing can be forced: wait until `pb config status --json` shows a remote_revision, then run this again", item.Alias))
	}
	request := api.ConfigForceRequest{
		Scope: "config", ExpectedRemoteRevision: item.RemoteRevision, ExpectedAssignmentVersion: item.AssignmentVersion,
		Action: "force_" + direction, Confirmation: "FORCE " + strings.ToUpper(direction),
	}
	if c.Args().Len() == 3 {
		conflict, findErr := findConfigConflict(item, c.Args().Get(2))
		if findErr != nil {
			return findErr
		}
		request.Scope, request.Path, request.ConflictRevision = "path", conflict.Path, conflict.Revision
	}
	if err := confirmContextMutation(c, "config-force:"+item.EnvironmentID+":"+direction+":"+request.Scope+":"+request.Path+":"+request.ConflictRevision, fmt.Sprintf("Force %s for %s scope on %s (%s)? This queues a recoverable config sync operation.", direction, request.Scope, item.Alias, item.EnvironmentID)); err != nil {
		return err
	}
	operation, err := client.ForceConfig(c.Context, item.EnvironmentID, request)
	if err != nil {
		return friendlyCommandError(err)
	}
	if c.Bool("json") {
		return json.NewEncoder(c.Writer).Encode(map[string]any{"version": "1", "operation": operation, "outcome": "queued"})
	}
	fmt.Fprintf(c.Writer, "Queued force %s for %s on %s.\n", direction, request.Scope, item.Alias)
	return nil
}

func loadSelectedConfigStatus(c *command.Context, requested string) (api.ConfigSyncStatus, []api.ConfigSyncEnvironmentState, error) {
	client, err := backendClient(c)
	if err != nil {
		return api.ConfigSyncStatus{}, nil, err
	}
	status, err := client.ConfigSyncStatus(c.Context)
	if err != nil {
		return api.ConfigSyncStatus{}, nil, friendlyCommandError(err)
	}
	items, err := selectConfigEnvironments(status.Environments, bareMachineName(c.Context, client, requested))
	return status, items, err
}

func selectConfigEnvironments(items []api.ConfigSyncEnvironmentState, requested string) ([]api.ConfigSyncEnvironmentState, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return items, nil
	}
	matches := make([]api.ConfigSyncEnvironmentState, 0, 1)
	for _, item := range items {
		if item.EnvironmentID == requested || item.MachineID == requested || strings.EqualFold(item.Alias, requested) {
			matches = append(matches, item)
		}
	}
	if len(matches) == 1 {
		return matches, nil
	}
	if len(matches) > 1 {
		return nil, configSyncRefusal(fmt.Sprintf("Configuration machine %q is ambiguous; use its stable ID from `pb config status`.", requested))
	}
	return nil, configSyncRefusal(fmt.Sprintf("Configuration machine %q was not found. Run `pb config status` to see the machines with configuration.", requested))
}

func findConfigConflict(item api.ConfigSyncEnvironmentState, requested string) (api.ConfigSyncPathSummary, error) {
	for _, conflict := range item.Conflicts {
		if conflict.Path == requested {
			return conflict, nil
		}
	}
	return api.ConfigSyncPathSummary{}, configSyncRefusal(fmt.Sprintf("%s has no configuration conflict at %q, so there is nothing to compare or resolve. Run `pb config status` to see current conflicts.", item.Alias, requested))
}

// namedConfigRepository finds a repository by its name, "owner/name" or "name". One's own comes before one a team's policy
// gave a machine: that one is chosen by the policy, never by a name.
func namedConfigRepository(items []api.ConfigRepository, name string) (api.ConfigRepository, error) {
	for _, team := range []bool{false, true} {
		var some []api.ConfigRepository
		var names []string
		for _, item := range items {
			if (item.TeamID != "") == team {
				some, names = append(some, item), append(names, item.DisplayName)
			}
		}
		at, several := configsync.Named(name, names)
		if several {
			return api.ConfigRepository{}, configSyncRefusal(fmt.Sprintf("More than one connected repository is called %q. Write its whole name, like owner/name (see `pb config repository list`).", name))
		}
		if at >= 0 {
			return some[at], nil
		}
	}
	return api.ConfigRepository{}, configSyncRefusal(fmt.Sprintf("No connected config repository is called %q. See `pb config repository list`, or connect it with `pb config repository connect`.", name))
}
