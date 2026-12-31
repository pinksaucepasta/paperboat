package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	sharedconfigsync "github.com/pinksaucepasta/paperboat/shared/configsync"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/spf13/cobra"
)

func configSyncCobraCommand() *cobra.Command {
	group := &cobra.Command{Use: "sync", Short: "Validate and apply this machine's configuration file"}
	path := &cobra.Command{Use: "path", Short: "Show the authoritative machine configuration path", Args: commandArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		path, err := configsync.DefaultMachineSourcePath()
		if err != nil {
			return err
		}
		if jsonOutputRequested(cmd) {
			return writeCLIJSON(cmd.OutOrStdout(), map[string]string{"path": path})
		}
		fmt.Fprintln(cmd.OutOrStdout(), path)
		return nil
	}}
	init := &cobra.Command{Use: "init", Short: "Create an empty machine configuration without overwriting existing files", Args: commandArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		path, err := configsync.DefaultMachineSourcePath()
		if err != nil {
			return err
		}
		if err := initMachineConfigSource(path); err != nil {
			return err
		}
		if jsonOutputRequested(cmd) {
			return writeCLIJSON(cmd.OutOrStdout(), map[string]string{"path": path})
		}
		fmt.Fprintln(cmd.OutOrStdout(), path)
		return nil
	}}
	path.Flags().Bool("json", false, "print the authoritative path as JSON")
	init.Flags().Bool("json", false, "print the initialized path as JSON")
	schema := &cobra.Command{Use: "schema", Short: "Print the config sync file JSON Schema", Long: `Print the JSON Schema of config-sync.jsonc, the shared file in a repository and a
machine's own file, for editors and AI agents that write it. The schema is built into pb,
so this command works offline and needs no sign-in. Its $id names this release; each
release also publishes it as config-sync.schema.json, which a file's "$schema" key can point at.`, Example: "  pb config sync schema > config-sync.schema.json", Args: commandArgs(cobra.NoArgs), RunE: func(cmd *cobra.Command, _ []string) error {
		return writeSchema(cmd.OutOrStdout(), sharedconfigsync.Schema, "config-sync")
	}}
	group.AddCommand(path, init, schema)
	for _, operation := range []string{"validate", "apply"} {
		short := "Review the effective file configuration on this machine"
		if operation == "apply" {
			short = "Apply the reviewed file configuration to this machine"
		}
		cmd := &cobra.Command{Use: operation, Short: short, Args: commandArgs(cobra.NoArgs)}
		cmd.Flags().String("repository", "", "name of the connected repository to start with (pb config repository list)")
		cmd.Flags().Bool("json", false, "print safe effective projection as JSON")
		if operation == "apply" {
			addYesFlag(cmd)
		}
		cmd.RunE = func(cmd *cobra.Command, args []string) error {
			return runConfigSyncSourceCommand(cmd, args, operation == "apply")
		}
		group.AddCommand(cmd)
	}
	return group
}

func initMachineConfigSource(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return configsync.ErrSourceConfigInvalid
	}
	if err := configsync.EnsureRepositoryCredentialRoot(filepath.Dir(path)); err != nil {
		return err
	}
	file, err := configsync.CreateSourceFile(path)
	if errors.Is(err, os.ErrExist) {
		return usageError{err: err, publicMessage: "Machine configuration already exists; edit the existing file."}
	}
	if err != nil {
		return configSourceInitializationFailure{cause: err}
	}
	if _, err = file.WriteString("// Paperboat config sync\n"); err != nil {
		return failConfigSourceInitialization(file, path, err)
	}
	if err = file.Sync(); err != nil {
		return failConfigSourceInitialization(file, path, err)
	}
	if err = file.Close(); err != nil {
		return removeFailedConfigSource(path, err)
	}
	return nil
}

type configSourceInitializationFailure struct{ cause error }

func (configSourceInitializationFailure) Error() string {
	return "Paperboat could not initialize the machine's config sync file."
}

func (e configSourceInitializationFailure) Unwrap() error { return e.cause }

func failConfigSourceInitialization(file *os.File, path string, cause error) error {
	if closeErr := file.Close(); closeErr != nil {
		cause = errors.Join(cause, closeErr)
	}
	return removeFailedConfigSource(path, cause)
}

func removeFailedConfigSource(path string, cause error) error {
	if removeErr := os.Remove(path); removeErr != nil && !onlyNotExistCause(removeErr) {
		cause = errors.Join(cause, removeErr)
	}
	return configSourceInitializationFailure{cause: cause}
}

type configSyncSourceBackend interface {
	ListConfigRepositories(context.Context) ([]api.ConfigRepository, error)
	ConfigRepositoryReadAccess(context.Context, string, string) (configsync.RepositoryReadAccess, error)
}
type configSyncProjection struct {
	SharedRevision     string                        `json:"shared_revision,omitempty"`
	Revision           string                        `json:"revision"`
	Enabled            bool                          `json:"enabled"`
	PullRepositoryID   string                        `json:"pull_repository_id"`
	PushRepositoryID   string                        `json:"push_repository_id"`
	Mode               string                        `json:"mode"`
	AutomaticUpdates   bool                          `json:"automatic_updates"`
	PathRules          []api.ConfigPathRule          `json:"path_rules"`
	RepositoryBindings []api.ConfigRepositoryBinding `json:"repository_bindings"`
	// Source says who chose the repository: "machine" (--repository, the machine file, an
	// earlier machine choice, a recipe) or "tag_rule" (a workspace policy config_sync rule).
	Source string `json:"source"`
	// Warnings are advice about the source files, not part of the approved
	// configuration, so they are left out of the confirmation scope.
	Warnings       []string `json:"warnings,omitempty"`
	repositoryName string
}

// configSyncMachineNames carries this machine's Paperboat name, which selects
// the shared file's [machine.<name>] section, and every machine name the
// account can see, which lets validate point out sections that match none.
type configSyncMachineNames struct {
	Own string
	All []string
}

func (n configSyncMachineNames) unknownSections(shared configsync.SourceConfig) []string {
	known := map[string]bool{}
	for _, name := range n.All {
		known[name] = true
	}
	var warnings []string
	for name := range shared.Machine {
		if !known[name] {
			warnings = append(warnings, fmt.Sprintf("The shared configuration has a [machine.%s] section, but no machine of yours is named %q. Check the name with `pb ls`.", name, name))
		}
	}
	sort.Strings(warnings)
	return warnings
}

func configSyncMachineNamesFor(machines []api.UserMachine, machineID string) configSyncMachineNames {
	var names configSyncMachineNames
	for _, machine := range machines {
		names.All = append(names.All, machine.Alias)
		if machine.ID == machineID {
			names.Own = machine.Alias
		}
	}
	return names
}

func stringPointerValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// configRepositoryTarget finds the repository of a target: a file writes its name, and pb writes "#" and the ID for one
// that was chosen before (validateSourceConfig refuses that in a file).
func configRepositoryTarget(items []api.ConfigRepository, name string) (api.ConfigRepository, error) {
	id, chosen := strings.CutPrefix(name, "#")
	if !chosen {
		return namedConfigRepository(items, name)
	}
	for _, item := range items {
		if item.ID == id {
			return item, nil
		}
	}
	return api.ConfigRepository{}, configSyncRefusal("The repository this machine syncs from is no longer connected. Choose another with --repository (see `pb config repository list`).")
}

func assignmentBootstrapTarget(current api.ConfigAssignment) *configsync.RepositoryTarget {
	id := stringPointerValue(current.PullRepositoryID)
	if current.Mode == string(configsync.ModePushOnly) {
		id = ""
	}
	if id == "" && current.Mode != string(configsync.ModePullOnly) {
		id = stringPointerValue(current.PushRepositoryID)
	}
	if id == "" {
		return nil
	}
	target := &configsync.RepositoryTarget{Repository: "#" + id}
	for _, binding := range current.RepositoryBindings {
		if binding.RepositoryID == id {
			target.URL = binding.URL
			break
		}
	}
	return target
}
func effectivePrimaryTarget(effective configsync.EffectiveConfig) *configsync.RepositoryTarget {
	if effective.Mode == configsync.ModePushOnly {
		return effective.Push
	}
	if effective.Mode == configsync.ModePullOnly {
		return effective.Pull
	}
	if effective.Pull != nil {
		return effective.Pull
	}
	return effective.Push
}
func sameSourceTarget(left, right *configsync.RepositoryTarget) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

// configRepositoryReadFailure names why the repository could not be read when
// the cause is something the user fixes in the repository.
func configRepositoryReadFailure(err error) error {
	switch {
	case errors.Is(err, configsync.ErrRepositoryEmpty):
		return commandRejection{reason: commandRejectConfigRepositoryEmpty}
	case errors.Is(err, configsync.ErrRepositoryBranchMissing):
		return commandRejection{reason: commandRejectConfigRepositoryBranch}
	case errors.Is(err, configsync.ErrGitRepositoryInvalid):
		return commandRejection{reason: commandRejectConfigRepositoryInvalid}
	case errors.Is(err, configsync.ErrRepositoryCredentials):
		return commandRejection{reason: commandRejectConfigRepositoryCredentials}
	case errors.Is(err, configsync.ErrRepositoryUnavailable):
		return commandRejection{reason: commandRejectConfigRepositoryUnavailable}
	case errors.Is(err, configsync.ErrRepositoryReadLimit):
		return configSyncRefusal("The repository is larger than config sync reads (64 MiB, 10,000 objects, 16 MiB per file). Use a small repository that holds only your configuration, then retry.")
	case errors.Is(err, configsync.ErrSourceConfigInvalid):
		return configSyncRefusal(fmt.Sprintf("The config repository's %s is not a valid config sync file (%v). Fix it in the repository, then retry.", configsync.SharedSourceConfigPath, err))
	}
	return err
}

// configSyncRefusal reports a configuration the user fixes. It is a usage
// failure, so the message is shown instead of the generic "could not finish".
func configSyncRefusal(message string) error {
	return usageError{err: errors.New(message), publicMessage: message, refusal: true}
}

// configSyncPathRuleRefusal turns a rejected path rule into a message that names the rule and what to change.
func configSyncPathRuleRefusal(err error) error {
	if errors.Is(err, configsync.ErrSourceConfigInvalid) {
		return configSyncRefusal(fmt.Sprintf("The config sync files do not work together (%v). Fix them, then retry.", err))
	}
	var rule *configsync.PathRuleError
	if !errors.As(err, &rule) {
		return err
	}
	if rule.Code == "unsupported_destination" {
		return configSyncRefusal(fmt.Sprintf("Config path rule %s: local_path is not valid on this machine. Drive letters and backslashes (C:\\...) work only on Windows; use ~/... or an absolute path here, or an [os.windows] section.", rule.RuleID))
	}
	return configSyncRefusal(rule.Error())
}

func configAssignmentMissingOnly(err error) bool {
	var response *api.APIError
	if !errors.As(err, &response) || response == nil || response.Status != http.StatusNotFound {
		return false
	}
	return commandAPIStatusMetadataOnly(err, response.Status)
}

func buildConfigSyncProjection(ctx context.Context, backend configSyncSourceBackend, machine configsync.SourceConfig, requested string, current api.ConfigAssignment, names configSyncMachineNames, cacheRoot, credentialRoot, home string, teamPolicy bool) (configSyncProjection, error) {
	if current.ConsentState == "revoked" {
		// A revoked assignment (an unassign, or the team removed the repository) names no repository this machine
		// may read; only the file decides now. Its version still fences the next write.
		current = api.ConfigAssignment{ID: current.ID, MachineID: current.MachineID, Version: current.Version, ConsentState: current.ConsentState}
	}
	repos, err := backend.ListConfigRepositories(ctx)
	if err != nil {
		return configSyncProjection{}, friendlyCommandError(err)
	}
	mode := configsync.ModeBidirectional
	if machine.Mode != nil {
		mode = *machine.Mode
	}
	primary := effectivePrimaryTarget(configsync.EffectiveConfig{Mode: mode, Pull: machine.Pull, Push: machine.Push})
	bootstrap := assignmentBootstrapTarget(current)
	if requested != "" {
		repository, err := configRepositoryTarget(repos, requested)
		if err != nil {
			return configSyncProjection{}, err
		}
		bootstrap = &configsync.RepositoryTarget{Repository: "#" + repository.ID}
	}
	if primary == nil {
		primary = bootstrap
	}
	shared := configsync.SourceConfig{}
	grants := map[string]configsync.RepositoryReadAccess{}
	resolve := func(target *configsync.RepositoryTarget) (api.ConfigRepository, configsync.RepositoryReadAccess, error) {
		repository, err := configRepositoryTarget(repos, target.Repository)
		if err != nil {
			return api.ConfigRepository{}, configsync.RepositoryReadAccess{}, err
		}
		key := repository.ID + "\x00" + target.URL
		access, exists := grants[key]
		if !exists {
			access, err = backend.ConfigRepositoryReadAccess(ctx, repository.ID, target.URL)
			if err != nil {
				return api.ConfigRepository{}, configsync.RepositoryReadAccess{}, friendlyCommandError(err)
			}
			grants[key] = access
		}
		if access.RepositoryID != repository.ID || (target.URL != "" && access.CloneURL != target.URL) || (target.Branch != "" && target.Branch != access.Branch) {
			return api.ConfigRepository{}, configsync.RepositoryReadAccess{}, configSyncRefusal("The repository grant does not match the configured target or branch. Check the repository, URL and branch in the machine configuration (`pb config sync path`).")
		}
		normalized, transport, err := configsync.NormalizeRepositoryEndpoint(access.CloneURL)
		if err != nil || normalized != access.CloneURL || transport != access.Transport || access.Capability != "repository_contents_read" || !access.ExpiresAt.After(serverclock.Now()) {
			return api.ConfigRepository{}, configsync.RepositoryReadAccess{}, configsync.ErrAuthorization
		}
		return repository, access, nil
	}
	var effective configsync.EffectiveConfig
	var sharedRevision string
	for attempt := 0; attempt < 2; attempt++ {
		team, name := "", "" // of a repository a team's connection reads
		if primary != nil {
			repository, access, err := resolve(primary)
			if err != nil {
				return configSyncProjection{}, err
			}
			team, name = repository.TeamID, repository.DisplayName
			shared, sharedRevision, err = configsync.ReadSharedRepositoryConfig(ctx, cacheRoot, credentialRoot, access, configsync.DefaultSourceConfigLimits())
			if err != nil {
				return configSyncProjection{}, configRepositoryReadFailure(err)
			}
		}
		effective, err = configsync.MergeAssignedConfigs(shared, machine, names.Own, home, teamPolicy, team != "")
		if err != nil {
			return configSyncProjection{}, configSyncPathRuleRefusal(err)
		}
		selected := effectivePrimaryTarget(effective)
		if selected == nil {
			selected = bootstrap
		}
		if sameSourceTarget(primary, selected) {
			break
		}
		if team != "" && sameSourceTarget(primary, effective.Push) {
			return configSyncProjection{}, configSyncRefusal(fmt.Sprintf("The repository %s can only be read here: it belongs to team %s. Name it under \"pull\" instead of \"push\" in the config sync file (`pb config sync path`).", name, team))
		}
		if attempt == 1 {
			return configSyncProjection{}, configSyncRefusal("The shared configuration changes its primary repository repeatedly. Define a stable pull/push repository in the machine configuration (`pb config sync path`).")
		}
		primary = selected
		shared = configsync.SourceConfig{}
	}
	if _, err := configsync.ResolveEffectiveConfig(home, effective); err != nil {
		return configSyncProjection{}, configSyncPathRuleRefusal(err)
	}
	projection := configSyncProjection{Revision: effective.Revision, SharedRevision: sharedRevision, Enabled: effective.Enabled, Mode: string(effective.Mode), AutomaticUpdates: effective.AutomaticUpdates, PathRules: []api.ConfigPathRule{}, RepositoryBindings: []api.ConfigRepositoryBinding{}, Warnings: names.unknownSections(shared)}
	for _, rule := range effective.PathRules {
		projection.PathRules = append(projection.PathRules, api.ConfigPathRule(rule))
	}
	if !effective.Enabled {
		return projection, nil
	}
	targets := []*configsync.RepositoryTarget{effective.Pull, effective.Push}
	for direction := range targets {
		if targets[direction] != nil {
			continue
		}
		targets[direction] = bootstrap
		if requested == "" {
			id := stringPointerValue(current.PullRepositoryID)
			if direction == 1 {
				id = stringPointerValue(current.PushRepositoryID)
			}
			if id != "" {
				targets[direction] = &configsync.RepositoryTarget{Repository: "#" + id}
				for _, binding := range current.RepositoryBindings {
					if binding.RepositoryID == id {
						targets[direction].URL = binding.URL
						break
					}
				}
			}
		}
		if targets[direction] == nil {
			targets[direction] = primary
		}
	}
	var repositoryNames []string
	for direction, target := range targets {
		if direction == 0 && effective.Mode == configsync.ModePushOnly || direction == 1 && effective.Mode == configsync.ModePullOnly {
			continue
		}
		if target == nil {
			return configSyncProjection{}, configSyncRefusal("No repository is selected for config sync. Run `pb config sync validate --repository <repository>` (see `pb config repository list`), or set \"pull\" or \"push\" to {\"repository\": \"<name>\"} in the machine configuration (`pb config sync path`).")
		}
		repository, _, err := resolve(target)
		if err != nil {
			return configSyncProjection{}, err
		}
		name := strings.TrimSpace(repository.DisplayName)
		if name == "" {
			name = strings.TrimSpace(repository.ExternalRef)
		}
		if name != "" && !slices.Contains(repositoryNames, name) {
			repositoryNames = append(repositoryNames, name)
		}
		if direction == 0 {
			projection.PullRepositoryID = repository.ID
		} else {
			projection.PushRepositoryID = repository.ID
		}
		if target.URL != "" {
			found := false
			for _, binding := range projection.RepositoryBindings {
				if binding.RepositoryID == repository.ID {
					if binding.URL != target.URL {
						return configSyncProjection{}, configSyncRefusal("One repository is bound to two different endpoints. Keep a single URL per repository in the machine configuration (`pb config sync path`).")
					}
					found = true
				}
			}
			if !found {
				projection.RepositoryBindings = append(projection.RepositoryBindings, api.ConfigRepositoryBinding{RepositoryID: repository.ID, URL: target.URL})
			}
		}
	}
	projection.repositoryName = strings.Join(repositoryNames, " and ")
	return projection, nil
}

func runConfigSyncSourceCommand(cmd *cobra.Command, args []string, apply bool) error {
	return runConfigSyncSourceCommandWithService(cmd, args, apply, manageConfigService)
}
func runConfigSyncSourceCommandWithService(cmd *cobra.Command, args []string, apply bool, manage func(context.Context, string, bool) error) error {
	path, err := configsync.DefaultMachineSourcePath()
	if err != nil {
		return err
	}
	machine, err := configsync.LoadSourceConfig(path, configsync.DefaultSourceConfigLimits())
	if errors.Is(err, configsync.ErrSourceConfigInvalid) {
		return configSyncRefusal(fmt.Sprintf("This machine's config-sync.jsonc is not a valid config sync file (%v). Fix it (`pb config sync path`), then retry.", err))
	}
	if err != nil {
		return err
	}
	store, err := runtimeIdentityStore()
	if err != nil {
		return configSyncRegistrationFailure{cause: err}
	}
	registration, err := store.Registration()
	if err := configSyncEnrollmentError(registration.MachineID, err); err != nil {
		return err
	}
	client, err := backendClient(actionContext(cmd, args))
	if err != nil {
		return err
	}
	current, err := client.ConfigAssignment(cmd.Context(), registration.MachineID)
	if err != nil && !configAssignmentMissingOnly(err) {
		return friendlyCommandError(err)
	}
	machines, err := client.ListUserMachines(cmd.Context())
	if err != nil {
		return friendlyCommandError(err)
	}
	credentialRoot, err := configRepositoryCredentialRoot()
	if err != nil {
		return err
	}
	stateRoot, err := localRuntimeStateRoot()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	requested, _ := cmd.Flags().GetString("repository")
	if strings.HasPrefix(requested, "#") { // pb's own mark for an ID, see configRepositoryTarget
		return localArgumentError("--repository takes the name of a connected repository (see `pb config repository list`).")
	}
	requested, rule, err := configSyncRuleChoice(cmd.Context(), client, registration.MachineID, machine, requested, current)
	if err != nil {
		return err
	}
	projection, err := buildConfigSyncProjection(cmd.Context(), client, machine, requested, current, configSyncMachineNamesFor(machines, registration.MachineID), filepath.Join(stateRoot, "config-sync", "repository-read"), credentialRoot, home, rule.Sync != "")
	if err != nil {
		return err
	}
	if name := projection.repositoryName; rule.RepositoryURL != "" && name != "" && name != rule.Repository {
		projection.Warnings = append(projection.Warnings, fmt.Sprintf("The repository team %s calls %q is connected as %q in your account. Write %q for it in your config sync files.", rule.TeamID, rule.Repository, name, name))
	}
	projection.Source = "machine"
	if rule.Sync != "" {
		projection.Source = "team_policy"
	} else if rule.RepositoryID != "" {
		projection.Source = "tag_rule"
	}
	if apply {
		c := actionContext(cmd, args)
		c.Context = context.WithValue(c.Context, confirmationCommandKey{}, cmd)
		scope := configSyncProjectionConfirmationScope(registration.MachineID, current.Version, projection)
		repository := projection.repositoryName
		if repository == "" {
			repository = "this repository"
		}
		impact := fmt.Sprintf("Anyone who can open %s can read the synced files, old versions included. Apply configuration revision %s to this machine (%s), %s, %d explicit mapped paths?", repository, projection.Revision, registration.MachineID, projection.Mode, len(projection.PathRules))
		if projection.Enabled && current.ID != "" && current.ConsentState == "accepted" {
			facts, err := client.ConfigWarning(cmd.Context(), registration.MachineID)
			if err != nil {
				return friendlyCommandError(err)
			}
			if from := facts.SyncsFrom; from != nil && from.RepositoryID != cmp.Or(projection.PullRepositoryID, projection.PushRepositoryID) {
				impact = configSyncReplaces(cmp.Or(configSyncMachineNamesFor(machines, registration.MachineID).Own, "This machine"), *from, repository, rule.Branch) + " " + impact
			}
		}
		if err := confirmContextMutationMessage(c, scope, impact, impact+" Run it again with --yes."); err != nil {
			return err
		}
		if !projection.Enabled {
			if current.ID != "" {
				if err := manage(cmd.Context(), registration.MachineID, false); err != nil {
					return err
				}
				if err := client.UnassignConfig(cmd.Context(), registration.MachineID, current.Version); err != nil {
					return errors.Join(friendlyCommandError(err), manage(cmd.Context(), registration.MachineID, true))
				}
			}
		} else {
			assignment, err := client.ConfigureConfigProjection(cmd.Context(), registration.MachineID, projection.PullRepositoryID, projection.PushRepositoryID, projection.Mode, projection.AutomaticUpdates, current.Version, projection.PathRules, projection.RepositoryBindings, projection.Revision, projection.Source)
			if err != nil {
				return friendlyCommandError(err)
			}
			if assignment.ConsentState == "pending" {
				warning, err := client.ConfigWarning(cmd.Context(), registration.MachineID)
				if err != nil {
					return friendlyCommandError(err)
				}
				if warning.Revision == "" || warning.Text == "" {
					return errors.New("server returned an incomplete configuration consent warning")
				}
				if _, err := client.AcceptConfigConsent(cmd.Context(), registration.MachineID, warning.Revision, assignment.Version); err != nil {
					return friendlyCommandError(err)
				}
			}
			if err := manage(cmd.Context(), registration.MachineID, true); err != nil {
				return err
			}
		}
	}
	jsonOutput, _ := cmd.Flags().GetBool("json")
	if jsonOutput {
		return writeCLIJSON(cmd.OutOrStdout(), projection)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Machine configuration: %s\nRevision: %s\nEnabled: %t · %s · %d path rules\n", path, projection.Revision, projection.Enabled, projection.Mode, len(projection.PathRules))
	if rule.RepositoryID != "" {
		workspace := "your personal policy"
		if rule.TeamID != "" {
			workspace = "the policy of team " + rule.TeamID
		}
		choice := ""
		if rule.AllowOtherRepository {
			choice = "; choose another with --repository"
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Repository: %s (chosen by %s rule for %s%s)\n", rule.Repository, workspace, rule.Target, choice)
	}
	for _, warning := range projection.Warnings {
		cliout.Warning(cmd.OutOrStdout(), warning)
	}
	if apply {
		fmt.Fprintln(cmd.OutOrStdout(), "Configuration applied to this machine.")
	}
	return nil
}

// configSyncReplaces says what a change takes the place of; the console says it in the same words (replacesText).
func configSyncReplaces(machine string, from api.ConfigSyncSource, to, branch string) string {
	old, to := configSyncNames(from, to, branch)
	return fmt.Sprintf("%s now syncs from %s. It will sync from %s instead. Files already on it stay until the new repository changes them.", machine, old, to)
}

// configSyncNames adds the branches where the names are the same: another branch, or another team's connection.
func configSyncNames(from api.ConfigSyncSource, to, branch string) (string, string) {
	if from.Name != to {
		return from.Name, to
	}
	if branch != "" {
		to += " (" + branch + ")"
	}
	return from.Name + " (" + from.Branch + ")", to
}

// configSyncRuleChoice returns the repository a workspace policy config_sync rule picks when the
// owner made no choice for this machine (--repository, pull/push in the machine file, or a
// machine-chosen assignment): precedence is machine choice > rule > none, unless the rule allows no
// other repository. A rule repository the owner has not connected yet is connected now
// (registration only; files sync after consent). It returns the name asked for, or "#" and the ID of the rule's.
func configSyncRuleChoice(ctx context.Context, client *api.Client, machineID string, machine configsync.SourceConfig, requested string, current api.ConfigAssignment) (string, api.ConfigMachineRule, error) {
	rule, err := client.ConfigMachineRule(ctx, machineID)
	if err != nil {
		return "", api.ConfigMachineRule{}, friendlyCommandError(err)
	}
	chosen := requested != "" || machine.Pull != nil || machine.Push != nil
	if chosen && !rule.AllowOtherRepository {
		return "", api.ConfigMachineRule{}, configSyncRefusal(fmt.Sprintf("The policy of team %s chooses this machine's config repository: %s. Run pb config sync apply without --repository and without pull or push in this machine's config-sync.jsonc.", rule.TeamID, rule.Repository))
	}
	if rule.AllowOtherRepository && (chosen || current.ID != "" && current.ConsentState != "revoked" && current.Source != "tag_rule" && current.Source != "team_policy") {
		return requested, api.ConfigMachineRule{}, nil
	}
	if !rule.Matched {
		return "", api.ConfigMachineRule{}, nil
	}
	if !rule.ReadOnly {
		rule.Sync = "" // it starts only from a repository the team connected
	}
	if rule.RepositoryID == "" && rule.RepositoryURL == "" {
		if rule.TeamID != "" {
			return "", api.ConfigMachineRule{}, configSyncRefusal(fmt.Sprintf("The policy of team %s chooses the config repository %s, which the team no longer has connected. An owner or admin connects it on Config sync in the console, or with `pb config repository connect --workspace %s`.", rule.TeamID, rule.Repository, rule.TeamID))
		}
		return "", api.ConfigMachineRule{}, configSyncRefusal(fmt.Sprintf("Your policy chooses the config repository %s with the branch %s, which is not connected. Connect it with `pb config repository connect --branch %s`, or choose another with --repository.", rule.Repository, rule.Branch, rule.Branch))
	}
	if rule.RepositoryID == "" {
		mine, err := client.ListConfigRepositories(ctx)
		if err != nil {
			return "", api.ConfigMachineRule{}, friendlyCommandError(err)
		}
		// By the team's name, unless the owner has this repository under another name or another one under this: then the
		// server keeps or makes one.
		name := rule.Repository
		if slices.ContainsFunc(mine, func(r api.ConfigRepository) bool {
			return r.TeamID == "" && (r.ExternalRef == rule.RepositoryURL || strings.EqualFold(r.DisplayName, name))
		}) {
			name = ""
		}
		repository, err := client.ConnectCustomConfigRepository(ctx, rule.RepositoryURL, name, rule.Branch)
		if err != nil {
			return "", api.ConfigMachineRule{}, friendlyCommandError(err)
		}
		rule.RepositoryID = repository.ID
	}
	return "#" + rule.RepositoryID, rule, nil
}

func configSyncProjectionConfirmationScope(machineID string, version int64, projection configSyncProjection) string {
	projection.Warnings = nil
	data, _ := json.Marshal(projection)
	digest := sha256.Sum256(data)
	return fmt.Sprintf("config-sync-source:%s:%d:%x", machineID, version, digest)
}
