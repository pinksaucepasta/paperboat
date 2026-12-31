package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/workspacepref"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"github.com/spf13/cobra"
)

const workspacePreferenceVersion = workspacepref.Version

var (
	workspacePreferencePath = workspacepref.Path
	loadWorkspaceDefault    = workspacepref.LoadActive
)

type workspaceInvocationKey struct{}

type workspaceEnvironmentFile struct {
	Version   int    `json:"version"`
	MachineID string `json:"machine_id"`
}

func workspaceSwitchCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "switch [workspace]",
		Short: "Switch the active Personal or team workspace",
		Long:  "Choose an available workspace for resource discovery and new operations. Running operations and this machine's enrollment remain unchanged. Use Personal for personally owned resources or a team slug for team resources; switching never changes the machine selected for enrollment. The selected workspace is saved for this account and server. A team that needs company sign-in asks first, opens the sign-in page in the browser, or shows its link, and waits until you are signed in; without a terminal it ends with an error instead. --workspace overrides PAPERBOAT_WORKSPACE, which overrides the saved default; without either, Personal is active.",
		Args:  commandArgs(cobra.MaximumNArgs(1)),
		RunE: func(command *cobra.Command, args []string) error {
			return actionSwitchWorkspace(command, args)
		},
	}
}

func actionSwitchWorkspace(command *cobra.Command, args []string) error {
	_, err := selectWorkspace(command, args)
	return err
}

func selectWorkspace(command *cobra.Command, args []string) (bool, error) {
	ctx := actionContext(command, args)
	cfg, store, profile, err := e2eeWorkspaceIdentity(ctx)
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(profile.Account.ID) == "" {
		return false, errors.New("the signed-in account has no stable ID; sign in again before switching workspaces")
	}
	source := (&sessionauth.Source{Store: store, Issuer: cfg.ServerURL}).WithContext(ctx.Context)
	credential, err := source.Credential()
	if err != nil {
		return false, err
	}
	client := api.New(cfg.ServerURL, credential, serverHTTPClient(ctx.Context))
	client.SetCredentialSource(source) // waiting for a company sign-in can outlast the credential
	var workspaces []clientapi.Workspace
	list := func(listCtx context.Context) error {
		page, err := client.ListWorkspaces(listCtx)
		workspaces = page.Items
		return err
	}
	if selector.ScreenActive() {
		err = homeLoading(command, "Workspace", "Loading your workspaces", list)
	} else {
		err = list(ctx.Context)
	}
	if err != nil {
		return false, friendlyCommandError(err)
	}
	use := func(id string) (bool, error) {
		if index := slices.IndexFunc(workspaces, func(item clientapi.Workspace) bool { return item.ID == id }); index >= 0 && workspaces[index].NeedsSignIn() {
			if err := tokenNeedsApproval(command, profile); err != nil {
				return false, err
			}
			if err := companySignIn(command, client, profile.Account.Email, workspaces[index]); err != nil {
				return false, err
			}
		}
		err := saveSelectedWorkspace(command, cfg, profile.Account.ID, id, workspaces)
		return err == nil, err
	}
	if len(args) == 1 {
		return use(strings.TrimSpace(args[0]))
	}
	selectedWorkspace, err := effectiveWorkspace(command)
	if err != nil {
		return false, err
	}
	if !hostDependenciesOf(command.Context()).isTerminal() {
		return false, localArgumentError("pb switch needs a workspace when it has no terminal to ask in. Run `pb switch personal` or `pb switch <team-slug>`.")
	}
	if selector.ScreenActive() && len(workspaces) == 1 && workspaces[0].ID == selectedWorkspace {
		selector.SetNotice(workspaces[0].Name + " is your only workspace. Every team you join adds one.")
		return false, nil
	}
	items := make([]selector.Item, 0, len(workspaces))
	for _, workspace := range workspaces {
		description := workspace.Kind
		if workspace.Role != "" {
			description += " · " + workspace.Role
		}
		if workspace.ID == selectedWorkspace {
			description += " · current"
		}
		if workspace.NeedsSignIn() {
			description += " · needs company sign-in"
		}
		items = append(items, selector.Item{ID: workspace.ID, Title: workspace.Name, Description: description, Search: workspace.ID + " " + workspace.Name})
	}
	selection, err := workspaceDependenciesOf(command.Context()).choose(selector.Options{
		Context: command.Context(), Title: "Switch workspace", Subtitle: "Resource discovery and new operations use this workspace",
		Items: items, Empty: "No workspaces are available", Select: "switch", Selected: selectedWorkspace,
		Stdin: os.Stdin, Output: command.ErrOrStderr(),
	})
	if err != nil {
		if errors.Is(err, selector.ErrCanceled) {
			return false, nil
		}
		return false, err
	}
	return use(selection.ID)
}

func saveSelectedWorkspace(command *cobra.Command, cfg *config.Config, accountID, selector string, available []clientapi.Workspace) error {
	selector = strings.TrimSpace(selector)
	if err := api.ValidateWorkspaceSelector(selector); err != nil {
		return invocationError(err)
	}
	var selected *clientapi.Workspace
	for index := range available {
		if available[index].ID == selector {
			selected = &available[index]
			break
		}
	}
	if selected == nil {
		return localArgumentError("that workspace is not available to this account. Choose a listed workspace or run `pb switch personal`.")
	}
	if err := saveWorkspaceDefault(cfg, cfg.ServerURL, accountID, selector); err != nil {
		return fmt.Errorf("save active workspace: %w", err)
	}
	// The daemon names local machines after this workspace before it answers, from what it holds when it can.
	if err := applyLocalWorkspace(command.Context()); err != nil {
		fmt.Fprintf(command.ErrOrStderr(), "Warning: refreshing local machine names failed (%v). If the Paperboat service runs, run `pb switch %s` again.\n", err, selector)
	}
	if strings.TrimSpace(os.Getenv("PAPERBOAT_WORKSPACE")) == "" {
		_, err := fmt.Fprintf(command.OutOrStdout(), "Switched active workspace to %s. New commands use this scope; running operations are unchanged.\n", selected.Name)
		return err
	}
	_, err := fmt.Fprintf(command.OutOrStdout(), "Saved %s as the default workspace. PAPERBOAT_WORKSPACE overrides it for commands that set that variable.\n", selected.Name)
	return err
}

func captureWorkspaceInvocation(command *cobra.Command, args []string) error {
	if workspaceIndependentCommand(command) {
		return nil
	}
	// A direct switch is a recovery path even if the previously saved selector
	// is malformed or has been revoked. Its argument is the target, so do not
	// let an old default or PAPERBOAT_WORKSPACE prevent selecting Personal.
	if command.Name() == "switch" && len(args) == 1 {
		selected, err := validateWorkspaceSelection(args[0], "switch target")
		if err != nil {
			return err
		}
		command.SetContext(context.WithValue(command.Context(), workspaceInvocationKey{}, selected))
		return nil
	}
	selected, err := resolveWorkspaceInvocation(command)
	if err != nil {
		return err
	}
	ctx := context.WithValue(command.Context(), workspaceInvocationKey{}, selected)
	if explicitWorkspaceSelection(command) {
		ctx = context.WithValue(ctx, workspaceExplicitKey{}, true)
	}
	if selected == "personal" {
		// The personal workspace is the signed-in account's own machines; knowing the account lets
		// a command resolve its target from the daemon's snapshot instead of the full catalog.
		if cfg, cfgErr := workspaceConfig(configPathFlag(command), workspaceServerOverride(command)); cfgErr == nil {
			if account, accountErr := workspaceAccountID(cfg); accountErr == nil && account != "" {
				ctx = context.WithValue(ctx, personalWorkspaceAccountKey{}, account)
			}
		}
	}
	command.SetContext(ctx)
	return nil
}

// workspaceExplicitKey marks a workspace the user chose for this command (--workspace or
// PAPERBOAT_WORKSPACE); machine names then resolve only there.
type workspaceExplicitKey struct{}

func explicitWorkspaceSelection(command *cobra.Command) bool {
	if root := command.Root(); root != nil {
		if flag := root.PersistentFlags().Lookup("workspace"); flag != nil && flag.Changed {
			return true
		}
	}
	return strings.TrimSpace(os.Getenv("PAPERBOAT_WORKSPACE")) != ""
}

func workspaceExplicit(ctx context.Context) bool {
	explicit, _ := ctx.Value(workspaceExplicitKey{}).(bool)
	return explicit
}

// personalWorkspaceAccountKey holds the signed-in account when the personal workspace is selected.
type personalWorkspaceAccountKey struct{}

func workspaceIndependentCommand(command *cobra.Command) bool {
	if command == nil {
		return false
	}
	parts := strings.Fields(command.CommandPath())
	if len(parts) < 2 {
		return false
	}
	switch parts[1] {
	case "login", "auth", "daemon", "doctor", "fresh", "install", "manual-install", "pair", "relay", "setup", "uninstall", "update", "version":
		return true
	case "machine":
		return len(parts) > 2 && parts[2] == "add"
	default:
		return false
	}
}

func resolveWorkspaceInvocation(command *cobra.Command) (string, error) {
	root := command.Root()
	if root != nil {
		if flag := root.PersistentFlags().Lookup("workspace"); flag != nil && flag.Changed {
			return validateWorkspaceSelection(flag.Value.String(), "--workspace")
		}
	}
	if value := strings.TrimSpace(os.Getenv("PAPERBOAT_WORKSPACE")); value != "" {
		return validateWorkspaceSelection(value, "PAPERBOAT_WORKSPACE")
	}
	cfg, err := workspaceConfig(configPathFlag(command), workspaceServerOverride(command))
	if err != nil {
		return "", err
	}
	accountID, err := workspaceAccountID(cfg)
	if err != nil {
		if errors.Is(err, config.ErrNoCredentials) {
			return "personal", nil
		}
		return "", fmt.Errorf("read active workspace identity: %w", err)
	}
	if accountID == "" {
		return "personal", nil
	}
	selected, err := loadWorkspaceDefault(cfg, cfg.ServerURL, accountID)
	if err != nil {
		return "", fmt.Errorf("read active workspace: %w", err)
	}
	if selected == "" {
		selected = "personal"
	}
	return validateWorkspaceSelection(selected, "saved workspace")
}

func effectiveWorkspace(command *cobra.Command) (string, error) {
	if selected, ok := command.Context().Value(workspaceInvocationKey{}).(string); ok && selected != "" {
		return selected, nil
	}
	if root := command.Root(); root != nil {
		if flag := root.PersistentFlags().Lookup("workspace"); flag != nil && flag.Changed {
			return validateWorkspaceSelection(flag.Value.String(), "--workspace")
		}
	}
	if value := strings.TrimSpace(os.Getenv("PAPERBOAT_WORKSPACE")); value != "" {
		return validateWorkspaceSelection(value, "PAPERBOAT_WORKSPACE")
	}
	return resolveWorkspaceInvocation(command)
}

func validateWorkspaceSelection(value, source string) (string, error) {
	value = strings.TrimSpace(value)
	if err := api.ValidateWorkspaceSelector(value); err != nil {
		return "", usageError{err: fmt.Errorf("invalid %s: %w", source, err), publicMessage: source + " is not a valid workspace name or ID."}
	}
	return value, nil
}

func workspaceFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	selected, ok := ctx.Value(workspaceInvocationKey{}).(string)
	return selected, ok && selected != ""
}

func workspaceForCommandContext(commandContext *command.Context) (string, error) {
	if commandContext == nil {
		return "", errors.New("Paperboat command context is missing")
	}
	if selected, ok := workspaceFromContext(commandContext.Context); ok {
		return selected, nil
	}
	if selected := strings.TrimSpace(commandContext.String("workspace")); selected != "" {
		return validateWorkspaceSelection(selected, "--workspace")
	}
	if selected := strings.TrimSpace(os.Getenv("PAPERBOAT_WORKSPACE")); selected != "" {
		return validateWorkspaceSelection(selected, "PAPERBOAT_WORKSPACE")
	}
	cfg, err := workspaceConfig(commandContext.String("config"), commandContext.String("server"))
	if err != nil {
		return "", err
	}
	accountID, err := workspaceAccountID(cfg)
	if errors.Is(err, config.ErrNoCredentials) || accountID == "" && err == nil {
		return "personal", nil
	}
	if err != nil {
		return "", err
	}
	selected, err := loadWorkspaceDefault(cfg, cfg.ServerURL, accountID)
	if err != nil {
		return "", err
	}
	if selected == "" {
		selected = "personal"
	}
	return validateWorkspaceSelection(selected, "saved workspace")
}

func newWorkspaceAPIClient(commandContext *command.Context, server string, source config.AuthSource) (*api.Client, error) {
	credential, err := source.Credential()
	if err != nil && !api.Unreachable(err) {
		return nil, err
	}
	return newWorkspaceAPIClientWith(commandContext, server, source, credential)
}

// serverHTTPClient sends a command's server requests over the running daemon's open connection, else over its own.
func serverHTTPClient(ctx context.Context) *http.Client {
	paths, err := hostDependenciesOf(ctx).daemonPaths()
	if err != nil {
		return nil // api.New's own client
	}
	return api.HTTPClientOver(func(direct http.RoundTripper) http.RoundTripper {
		return localapi.ServerRelayTransport(paths.SocketPath, direct)
	})
}

// newWorkspaceAPIClientWith is newWorkspaceAPIClient for a caller that already holds the credential (or knows Paperboat
// is unreachable and holds none): it makes no token refresh of its own.
func newWorkspaceAPIClientWith(commandContext *command.Context, server string, source config.AuthSource, credential config.Credential) (*api.Client, error) {
	client := api.New(server, credential, serverHTTPClient(commandContext.Context))
	client.SetCredentialSource(source)
	selected, err := workspaceForCommandContext(commandContext)
	if err != nil {
		return nil, err
	}
	if err := client.SetWorkspace(selected); err != nil {
		return nil, err
	}
	return client, nil
}

func workspaceConfig(configPath, serverOverride string) (*config.Config, error) {
	cfg, err := config.Load(configPath)
	if err != nil {
		return nil, err
	}
	if value := strings.TrimSpace(serverOverride); value != "" {
		cfg.ServerURL, err = config.NormalizeServerURL(value)
		if err != nil {
			return nil, err
		}
	} else if strings.TrimSpace(cfg.ServerURL) != "" {
		cfg.ServerURL, err = config.NormalizeServerURL(cfg.ServerURL)
		if err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

func workspaceServerOverride(command *cobra.Command) string {
	if root := command.Root(); root != nil {
		if flag := root.PersistentFlags().Lookup("server"); flag != nil {
			return flag.Value.String()
		}
	}
	return ""
}

func workspaceAccountID(cfg *config.Config) (string, error) {
	if cfg == nil || strings.TrimSpace(cfg.ServerURL) == "" {
		return "", nil
	}
	store, err := readOnlyWorkspaceProfileStore(cfg)
	if err != nil {
		return "", err
	}
	profile, err := store.Load(cfg.ServerURL)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(profile.Account.ID), nil
}

func readOnlyWorkspaceProfileStore(cfg *config.Config) (config.ProfileStore, error) {
	defaultDir, err := config.DefaultCredentialDir()
	if err != nil {
		return config.ProfileStore{}, err
	}
	dir := cfg.Auth.ProfileDir
	if dir == "" {
		dir = defaultDir
	} else if !filepath.IsAbs(dir) {
		return config.ProfileStore{}, errors.New("auth.profile_dir must be an absolute path")
	}
	return config.ProfileStore{Path: filepath.Clean(dir)}, nil
}

func saveWorkspaceDefault(cfg *config.Config, server, accountID, selected string) error {
	path, err := workspacePreferencePath(cfg, server, accountID, "active")
	if err != nil {
		return err
	}
	if err := api.ValidateWorkspaceSelector(selected); err != nil {
		return err
	}
	return writeWorkspaceRecord(path, workspacepref.File{Version: workspacePreferenceVersion, Workspace: selected})
}

func workspaceLastEnvironment(cfg *config.Config, server, accountID, selected string) (string, error) {
	path, err := workspacePreferencePath(cfg, server, accountID, "machine:"+selected)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var stored workspaceEnvironmentFile
	if err := json.Unmarshal(data, &stored); err != nil {
		return "", fmt.Errorf("parse last machine preference: %w", err)
	}
	if stored.Version != workspacePreferenceVersion {
		return "", errors.New("unsupported last machine preference")
	}
	return strings.TrimSpace(stored.MachineID), nil
}

func rememberWorkspaceEnvironment(commandContext *command.Context, cfg *config.Config, machineID string) error {
	selected, err := workspaceForCommandContext(commandContext)
	if err != nil {
		return err
	}
	accountID, err := workspaceAccountID(cfg)
	if err != nil {
		return err
	}
	if accountID == "" {
		return errors.New("cannot remember a machine without a stable account ID")
	}
	previous, err := workspaceLastEnvironment(cfg, cfg.ServerURL, accountID, selected)
	if err != nil {
		return err
	}
	if previous == strings.TrimSpace(machineID) {
		return nil
	}
	path, err := workspacePreferencePath(cfg, cfg.ServerURL, accountID, "machine:"+selected)
	if err != nil {
		return err
	}
	return writeWorkspaceRecord(path, workspaceEnvironmentFile{Version: workspacePreferenceVersion, MachineID: strings.TrimSpace(machineID)})
}

func writeWorkspaceRecord(path string, value any) error {
	// A plain MkdirAll on Windows gives the directory the creating token's default DACL: made from an elevated ssh session it
	// excludes the user, and a normal console then fails with "Access is denied" (X-24, pb connect).
	if err := store.EnsurePrivateDirectory(filepath.Dir(path)); err != nil {
		return fmt.Errorf("create workspace preference directory: %w", err)
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("encode workspace preference: %w", err)
	}
	data = append(data, '\n')
	if err := atomicfile.Write(path, data, atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return fmt.Errorf("write workspace preference: %w", err)
	}
	return nil
}

func e2eeWorkspaceIdentity(commandContext *command.Context) (*config.Config, config.ProfileStore, config.Profile, error) {
	cfg, err := workspaceConfig(commandContext.String("config"), commandContext.String("server"))
	if err != nil {
		return nil, config.ProfileStore{}, config.Profile{}, err
	}
	if cfg.ServerURL == "" {
		return nil, config.ProfileStore{}, config.Profile{}, errors.New("Paperboat server is not configured; set server_url or use --server")
	}
	store, err := config.ProfileStoreFor(cfg)
	if err != nil {
		return nil, config.ProfileStore{}, config.Profile{}, err
	}
	profile, err := store.Load(cfg.ServerURL)
	if err != nil {
		return nil, config.ProfileStore{}, config.Profile{}, err
	}
	return cfg, store, profile, nil
}

// managedSSHEnvironment carries the invocation's scope to fresh proxy and
// known-host callbacks without changing the user's saved workspace.
func managedSSHEnvironment(commandContext *command.Context, environment []string) ([]string, error) {
	selected, err := workspaceForCommandContext(commandContext)
	if err != nil {
		return nil, err
	}
	result := make([]string, 0, len(environment)+1)
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if name == "PAPERBOAT_WORKSPACE" || runtime.GOOS == "windows" && strings.EqualFold(name, "PAPERBOAT_WORKSPACE") {
			continue
		}
		result = append(result, entry)
	}
	return append(result, "PAPERBOAT_WORKSPACE="+selected), nil
}
