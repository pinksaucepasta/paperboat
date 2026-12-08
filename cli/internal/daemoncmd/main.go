package daemoncmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	previewruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/preview"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimeentry"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/tailnet"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/spf13/cobra"
)

var platformUpdateProbeCommand func() *cobra.Command

// The network registration retry schedule: doubling from a second to five minutes, jittered.
const (
	registerNetworkFirstRetry   = time.Second
	registerNetworkMaximumRetry = 5 * time.Minute
)

type dynamicNativePrivateGrantIssuer struct {
	serverURL string
	auth      *sessionauth.Source
	client    *http.Client
}

func (i dynamicNativePrivateGrantIssuer) IssueNativePrivateGrant(ctx context.Context, request api.NativePrivateGrantRequest) (api.NativePrivateGrant, error) {
	if i.auth == nil {
		return api.NativePrivateGrant{}, errors.New("native private access authentication is unavailable")
	}
	credential, err := i.auth.WithContext(ctx).Credential()
	if err != nil {
		return api.NativePrivateGrant{}, err
	}
	return api.New(i.serverURL, credential, i.client).IssueNativePrivateGrant(ctx, request)
}

// NewCommand exposes the persistent endpoint lifecycle beneath pb daemon.
func NewCommand() *cobra.Command {
	root := localDaemonCommand()
	root.Short = "Paperboat endpoint daemon"
	root.Hidden = false
	root.Version = buildinfo.Version
	root.PersistentFlags().String("config", "", "configuration file")
	root.PersistentFlags().String("server", "", "Paperboat server URL")
	root.Flags().Bool("foreground", false, "run the Paperboat service in the foreground as a container's main command (Linux)")
	root.Use = "daemon [--foreground [-- command...]]"
	root.Args = commandArgs(func(command *cobra.Command, args []string) error {
		if foreground, _ := command.Flags().GetBool("foreground"); foreground && command.ArgsLenAtDash() == 0 {
			return nil
		}
		return cobra.NoArgs(command, args)
	})
	localDaemon := root.RunE
	root.RunE = func(command *cobra.Command, args []string) error {
		if foreground, _ := command.Flags().GetBool("foreground"); foreground && len(args) > 0 {
			// pb daemon --foreground -- <command…>: the container's app runs as a child with the recipe ENV.
			code := foregroundWithChild(command, args)
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		}
		if foreground, _ := command.Flags().GetBool("foreground"); foreground {
			go recipeEnvForForeground(command) // a recipe container gets its ENV machine-wide
			if code := hostruntimecmd.RunForeground(command.Context(), command.OutOrStdout(), command.ErrOrStderr()); code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		}
		return localDaemon(command, args)
	}
	root.AddCommand(hostRuntimeCommand())
	root.AddCommand(hostdRuntimeCommand())
	root.AddCommand(sessionOwnerRuntimeCommand())
	root.AddCommand(carrierRuntimeCommand())
	root.AddCommand(runtimeWorkerCommand())
	root.AddCommand(updatedRuntimeCommand())
	root.AddCommand(bootstrapRuntimeCommand())
	root.AddCommand(activatorRuntimeCommand())
	root.AddCommand(localDaemonRuntimeCommand())
	root.AddCommand(windowsSSHDServiceCommand())
	root.AddCommand(windowsSSHGenerationCommand())
	root.AddCommand(consoleModeQueryCommand())
	root.AddCommand(privilegedHostServiceCommand())
	root.AddCommand(configRuntimeCommand())
	root.AddCommand(runDaemonCommand())
	root.AddCommand(daemonStartCommand())
	AddMachineGuardCommand(root)
	if platformUpdateProbeCommand != nil {
		root.AddCommand(platformUpdateProbeCommand())
	}
	return root
}

// recipeEnvForForeground loads the recipe's ENV machine-wide once paired and keeps it current; the
// foreground service in a container may run no recipe loop of its own.
func recipeEnvForForeground(command *cobra.Command) {
	defer safego.Report()
	f := foregroundRecipeEnv(command)
	f.values(command.Context())
	f.refresh(command.Context())
}

func foregroundWithChild(command *cobra.Command, argv []string) int {
	f := foregroundRecipeEnv(command)
	f.argv = argv
	f.service = func(ctx context.Context) int {
		return hostruntimecmd.RunForeground(ctx, command.OutOrStdout(), command.ErrOrStderr())
	}
	return f.run(command.Context())
}

func foregroundRecipeEnv(command *cobra.Command) foregroundChild {
	configPath, _ := command.Flags().GetString("config")
	keyPath := configPath
	if keyPath == "" {
		keyPath, _ = config.DefaultPath()
	}
	env := systemenv.Host(goruntime.GOOS)
	run := pbRunner(configPath)
	return foregroundChild{
		values: waitRecipeValues(keyPath, env, run, command.ErrOrStderr()),
		// In a container the recipe loop may not run: rewrite the values on a timer (pb removes them if
		// the recipe declines).
		refresh: func(ctx context.Context) {
			ticker := time.NewTicker(recipeEnvRefreshInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if _, isRecipe, _ := recipekey.Load(keyPath); isRecipe {
						_, _ = run(ctx, "env", "hook", "--install", "--system")
					}
				}
			}
		},
		stderr:  command.ErrOrStderr(),
		signals: foregroundSignals,
	}
}

type exitCodeError struct{ code int }

// ExitCodeError lets pb's final classifier see that a runtime command's exit status already had its owner: the
// failure was printed and reported where it happened (GO-N: this type was unknown to it, so every one was sent again).
type ExitCodeError = exitCodeError

func (e exitCodeError) Error() string                            { return "" }
func (e exitCodeError) ExitCode() int                            { return e.code }
func commandArgs(args cobra.PositionalArgs) cobra.PositionalArgs { return args }

var currentLocalDaemonPaths = localdaemon.CurrentUserPaths

func cliExecutable() (string, error) {
	executable, err := os.Executable()
	if err != nil {
		return "", err
	}
	return endpointbinary.CLI(executable)
}

func hostRuntimeCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "__runtime-host",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			code := hostruntimecmd.Execute(
				command.Context(), []string{"run"}, command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr(),
			)
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func hostdRuntimeCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "__runtime-hostd",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(command *cobra.Command, args []string) error {
			code := hostruntimecmd.Execute(command.Context(), append([]string{"hostd"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func runtimeWorkerCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "__runtime-worker",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(command *cobra.Command, args []string) error {
			code := hostruntimecmd.Execute(command.Context(), append([]string{"worker"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func updatedRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-updated", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"updated"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

// withServerFlag hands --server back to bootstrap: pb's persistent --server flag takes it out of the arguments
// of a command that disables flag parsing.
func withServerFlag(command *cobra.Command, args []string) []string {
	if flag := command.Root().PersistentFlags().Lookup("server"); flag != nil && flag.Value.String() != "" {
		return append([]string{"--server", flag.Value.String()}, args...)
	}
	return args
}

// bootstrapRuntimeCommand is the container supervisor's first-start pairing, run as the runtime user.
func bootstrapRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-bootstrap", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"bootstrap"}, withServerFlag(command, args)...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

func activatorRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-activate", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"activate"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

func localDaemonRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-local-daemon", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"local-daemon-service"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

func windowsSSHGenerationCommand() *cobra.Command {
	command := &cobra.Command{Use: "__runtime-ssh", Hidden: true, Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true,
		RunE: func(command *cobra.Command, _ []string) error {
			generation, err := command.Flags().GetString("generation")
			if err != nil {
				return err
			}
			return runWindowsSSHGeneration(command.Context(), generation)
		}}
	command.Flags().String("generation", "", "protected SSH generation")
	_ = command.MarkFlagRequired("generation")
	return command
}

func windowsSSHDServiceCommand() *cobra.Command {
	command := &cobra.Command{
		Use:    "__windows-sshd-service",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			return runWindowsSSHService()
		},
		SilenceUsage: true, SilenceErrors: true,
	}
	return command
}

// consoleModeQueryCommand is started by pty.Process.Interrupt inside a session's pseudoconsole to read whether Ctrl-C
// is a signal there; it reports through its exit code (pty.ExitInputProcessed / ExitInputRaw) and prints nothing.
func consoleModeQueryCommand() *cobra.Command {
	return &cobra.Command{Use: "__query-console-mode", Hidden: true, Args: commandArgs(cobra.NoArgs), SilenceUsage: true, SilenceErrors: true,
		RunE: func(*cobra.Command, []string) error {
			processed, err := pty.QueryConsoleInputProcessed()
			if err != nil {
				return err
			}
			if processed {
				os.Exit(pty.ExitInputProcessed)
			}
			os.Exit(pty.ExitInputRaw)
			return nil
		}}
}

func localDaemonCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "daemon",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) (resultErr error) {
			paths, err := currentLocalDaemonPaths()
			if err != nil {
				return err
			}
			cfg, machineID, err := enrolledConfig(func() (*config.Config, error) { return loadDaemonConfig(command) }, configuredMachineID, func(cfg *config.Config) error {
				return runAwaitingEnrollment(command.Context(), cfg, paths)
			})
			if err != nil {
				return err
			}
			authSource, err := sessionauth.NewSource(cfg)
			if err != nil {
				return err
			}
			authSource = authSource.WithContext(command.Context())
			source := &localdaemon.AuthenticatedMachineSource{ServerURL: cfg.ServerURL, Auth: authSource, SourceMachineID: machineID}
			source.ReportPeerApprovalSignerUnavailable = localdaemon.RateLimitedPeerApprovalReporter(time.Now, time.Minute, func(issue localdaemon.PeerApprovalSignerUnavailableError) {
				diagnosticlog.TryInfo("peer enrollment signer unavailable", "reason", "verifier_only", "pending_requests", issue.PendingRequests)
			})
			store, err := config.ProfileStoreFor(cfg)
			if err != nil {
				return coordinatorFailure("The daemon credential store could not be opened; run pb doctor before retrying.", err)
			}
			var managedConfig *localdaemon.ManagedSSHConfig
			profile, profileErr := store.Load(cfg.ServerURL)
			if profileErr != nil && profileErr != config.ErrNoCredentials {
				return coordinatorFailure("The daemon credential profile could not be loaded; run pb doctor before retrying.", profileErr)
			}
			if profileErr == nil {
				source.AutoApprovePeerEnrollments = func(ctx context.Context, client *api.Client, machines []api.UserMachine) error {
					return localdaemon.ApproveOwnedPeerEnrollments(ctx, store, profile, client, machines)
				}
				executable, executableErr := cliExecutable()
				if executableErr != nil {
					return executableErr
				}
				home, homeErr := os.UserHomeDir()
				if homeErr != nil {
					return homeErr
				}
				managedConfig = &localdaemon.ManagedSSHConfig{ServerURL: cfg.ServerURL, Auth: authSource, Store: store, AccountID: profile.Account.ID, CLIClientSessionID: profile.CLIClientSessionID, Home: home, RuntimeDirectory: paths.RuntimeRoot, Executable: executable, OwnerUID: uint32(os.Geteuid()), InheritedAgentSocket: os.Getenv("SSH_AUTH_SOCK")}
			}
			transportConfig := httptransport.DevelopmentConfig()
			transportConfig.UserAgent = "paperboat/" + buildinfo.Version
			if transportConfig.TLSConfig == nil {
				transportConfig.TLSConfig = &tls.Config{}
			}
			transportConfig.TLSConfig.MinVersion = tls.VersionTLS13
			transportConfig.CacheDNS = true
			peerHTTPTransport, err := httptransport.New(transportConfig)
			if err != nil {
				return err
			}
			// Every control-plane call shares one backoff, so a computer the account no longer accepts asks
			// about it rarely instead of once per loop iteration.
			controlTransport := &controlbackoff.Transport{Base: peerHTTPTransport, Host: controlHost(cfg.ServerURL)}
			source.HTTPClient = &http.Client{Transport: controlTransport}
			// steps is the daemon's one step tracker: failing start steps and loops show in pb status and pb doctor.
			steps := health.New(buildinfo.Version, nil, nil)
			authorityHealth := func(err error) {
				if err == nil {
					steps.Set(localdaemon.StepPeerAuthority, health.Ready, "", 0)
				} else {
					steps.Fail(localdaemon.StepPeerAuthority, err, 0)
				}
			}
			peerTunnel, err := tunnel.NewPeerTerminalTunnel(tunnel.PeerTerminalConfig{Issuer: cfg.ServerURL, Store: store, Auth: authSource, TLS: transportConfig.TLSConfig, HTTPClient: &http.Client{Transport: controlTransport}, OutputQueueChunks: cfg.Connect.TerminalOutputQueueChunks, AuthorityHealth: authorityHealth, LocalMachineID: machineID})
			if err != nil {
				return err
			}
			defer func() {
				if cleanupErr := peerTunnel.Close(); cleanupErr != nil {
					resultErr = coordinatorFailure("Paperboat daemon cleanup failed", resultErr, cleanupErr)
				}
			}()
			if profileErr == nil {
				// Peers learn this daemon's identity before its first command, so a failed registration is
				// retried with backoff until it succeeds instead of waiting for that command.
				go func() {
					_ = steps.Retry(command.Context(), localdaemon.StepRegisterNetwork, registerNetworkFirstRetry, registerNetworkMaximumRetry, func(ctx context.Context) error {
						registerCtx, cancelRegister := context.WithTimeout(ctx, 30*time.Second)
						defer cancelRegister()
						return peerTunnel.RegisterNetwork(registerCtx)
					})
				}()
			}
			coordinatorConfig := CoordinatorConfig{}
			if profileErr == nil {
				coordinatorConfig.AccountID = profile.Account.ID
				coordinatorConfig.AccountLabel = accountLabel(profile.Account)
				coordinatorConfig.ApprovePeer = func(ctx context.Context, machineID string, approved bool) error {
					credential, credentialErr := authSource.WithContext(ctx).Credential()
					if credentialErr != nil {
						return credentialErr
					}
					client := api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport})
					if !approved {
						// Revoking an enrollment is a server-side, account-wide action. It lives only
						// in `pb machine revoke`, which asks for a confirmation code.
						return ErrRevokeIsMachineRevoke
					}
					return localdaemon.ApproveOwnedMachineEnrollment(ctx, store, profile, client, machineID)
				}
			}
			if profileErr == nil {
				coordinatorConfig.ConsoleURL = cachedConsoleURL(func(ctx context.Context) (string, error) {
					credential, credentialErr := authSource.WithContext(ctx).Credential()
					if credentialErr != nil {
						return "", credentialErr
					}
					configuration, err := api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport}).ClientConfiguration(ctx)
					return configuration.ConsoleURL, err
				})
			}
			issuer := dynamicNativePrivateGrantIssuer{serverURL: cfg.ServerURL, auth: authSource, client: &http.Client{Transport: controlTransport}}
			access, accessErr := previewruntime.NewNativePrivateTCPAccess(previewruntime.NativePrivateTCPAccessConfig{Grants: issuer, DialSession: peerTunnel.DialPrivateSession})
			if accessErr != nil {
				return accessErr
			}
			coordinatorConfig.ReportReconcileError = func(err error) {
				if _, writeErr := fmt.Fprintf(command.ErrOrStderr(), "Paperboat could not reconcile local machine access: %s. Run `pb doctor`, then retry.\n", localdaemon.LocalAccessCause(err)); writeErr != nil {
					errorreport.Current().ObserveFailure(command.Context(), "paperboat-daemon", "connect", "lifecycle", "local_access_failed", writeErr)
				}
			}
			if !usermode.ForegroundChild() || os.Geteuid() == 0 {
				// The foreground (container) supervisor runs the machine guard in container mode when it is root, as
				// pb always is. A non-root container has no guard: dialing its socket only failed with not_found and
				// left the daemon degraded, so that unsupported case runs without local machine names.
				coordinatorConfig.DialMachine = access.DialMachine
				coordinatorConfig.ConnectNameClient = func(ctx context.Context) (guardedNameClient, error) {
					return machineguard.Connect(ctx, machineguard.DefaultSocket)
				}
				if usermode.ForegroundChild() {
					coordinatorConfig.ConnectNameClient = func(ctx context.Context) (guardedNameClient, error) {
						return awaitContainerGuard(ctx, containerGuardWait, func(ctx context.Context) (guardedNameClient, error) {
							return machineguard.Connect(ctx, machineguard.DefaultSocket)
						})
					}
				}
			}
			coordinator, err := NewCoordinator(coordinatorConfig)
			if err != nil {
				return err
			}
			if err = coordinator.Start(command.Context()); err != nil {
				return err
			}
			defer func() {
				if cleanupErr := coordinator.Stop(); cleanupErr != nil {
					resultErr = coordinatorFailure("Paperboat daemon cleanup failed", resultErr, cleanupErr)
				}
			}()
			fileTransfers, err := localdaemon.NewFileTransferBroker(peerTunnel)
			if err != nil {
				return err
			}
			return runWithCoordinatorFailure(command.Context(), coordinator.Errors(), func(ctx context.Context) error {
				latency := newRelayLatencyReporter(cfg.ServerURL, source.SourceMachineID, controlTransport, func(ctx context.Context) (config.Credential, error) {
					return authSource.WithContext(ctx).Credential()
				}, peerTunnel.NativeRelayCandidates)
				go func() {
					defer safego.Report()
					latency.Run(ctx)
				}()
				relayWatch := newRelayWatcher(peerTunnel.NativeRelayCandidates, peerTunnel.ObserveRelayLatencies, peerTunnel.NativeRelayProbeWake)
				go func() {
					defer safego.Report()
					relayWatch.Run(ctx)
				}()
				// A paired worker forwards invalidations over the existing local socket.
				// User-only installations retain the credential wait; no machine id polls.
				events, eventsErr := newDaemonMachineEvents(source.SourceMachineID, daemonHasWorker(), machineevents.UserWaiter(func(waitCtx context.Context, known map[string]int64) (map[string]int64, error) {
					credential, err := authSource.WithContext(waitCtx).Credential()
					if err != nil {
						return nil, err
					}
					return api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport}).WaitMachineEvents(waitCtx, source.SourceMachineID, known)
				}))
				if eventsErr != nil {
					return eventsErr
				}
				inventoryEvents := events.hub.Subscribe(machineevents.TopicInventory)
				accessEvents := events.hub.Subscribe(machineevents.TopicMachineAccess)
				servicesEvents := events.hub.Subscribe(machineevents.TopicMachineServices)
				recipeEvents := events.hub.Subscribe(machineevents.TopicRecipe)
				networkEvents := events.hub.Subscribe(machineevents.TopicPeerNetwork) // mesh joins move it too (migration 373)
				go func() {
					defer safego.Report()
					for {
						select {
						case <-ctx.Done():
							return
						case <-networkEvents.Changed():
							peerTunnel.RefreshNetwork()
						}
					}
				}()
				if err := events.start(ctx); err != nil {
					return err
				}
				defer events.stop(context.WithoutCancel(ctx))
				go refreshMachineServices(ctx, steps, coordinator, machineServicesFetcher(cfg.ServerURL, authSource, controlTransport), servicesEvents.Changed(), coordinator.ServicesNudge())
				// Only a machine paired from a recipe has a recipe key file; no file, no recipe loop or step.
				if _, isRecipe, _ := recipekey.Load(cfg.Path()); isRecipe && source.SourceMachineID != "" {
					fetchRecipe, reportRecipe := recipeClients(cfg.ServerURL, authSource, controlTransport)
					machineID := source.SourceMachineID
					machineSource, _ := configsync.DefaultMachineSourcePath()
					applier := &recipeApplier{statePath: recipeStatePath(cfg.Path()), machine: func() string { return recipeMachineName(paths.StateRoot, machineID) }, machineSource: machineSource, run: pbRunner(cfg.Path())}
					go refreshRecipe(ctx, steps, applier, cfg.Path(), fetchRecipe, reportRecipe, recipeEvents.Changed())
					go func() {
						defer safego.Report()
						refreshRecipeEnvironment(ctx, applier, recipeEnvRefreshInterval)
					}()
				}
				teamShared := &teamSharedMachines{}
				return runLocalDaemon(ctx, localdaemon.DaemonConfig{
					MachineEvents: events.receive, InventoryEvents: inventoryEvents, AccessEvents: accessEvents, LocalAccessChanged: coordinator.LocalAccessChanged(), Steps: steps,
					CredentialsEnded: func() bool {
						_, err := authSource.Credential()
						ended := localdaemon.AuthenticationRequired(err)
						if ended {
							go peerTunnel.ReleaseNative() // the engine stops reconnecting paths it can no longer authorize
						}
						return ended
					},
					Paths: paths, Source: source, ManagedSSH: managedConfig, IssuePeerStream: source.IssuePeerStream,
					OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
					SharedSSHMachines: teamShared.sshMachines,
					ReconcileMachines: func(ctx context.Context, machines []api.UserMachine) error {
						credential, err := authSource.WithContext(ctx).Credential()
						if err != nil {
							return fmt.Errorf("refresh local machine access credentials: %w", coordinatorOperationFailure("credentials", err))
						}
						scoped := func(workspace string) (*api.Client, error) {
							client := api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport})
							return client, client.SetWorkspace(workspace)
						}
						services, err := api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport}).MachineServices(ctx)
						if err != nil {
							return fmt.Errorf("refresh authorized local browser services: %w", coordinatorOperationFailure("browser_services", err))
						}
						// A team lookup failure must not take the account's own machines offline.
						var sharedErr error
						machines, sharedErr = teamShared.join(ctx, machines, scoped)
						if sharedErr != nil {
							diagnosticlog.TryWarn("machines shared by teams are unavailable; keeping the last known ones", "error", sharedErr)
						}
						if err := coordinator.ApplyMachines(ctx, machines, services); err != nil {
							return err
						}
						if step := coordinator.PendingLocalAccessStep(); step != "" {
							return localdaemon.LocalAccessPendingError{Step: step, Detail: coordinator.PendingLocalAccessDetail()}
						}
						return nil
					},
					OpenPeerStream: localdaemon.TunnelPeerStreamOpener(ctx, peerTunnel), ProbePeer: localdaemon.TunnelPeerProbe(peerTunnel), InspectorRequest: localdaemon.TunnelInspectorRequest(peerTunnel), FileTransfers: fileTransfers, InvalidatePeerAuthority: peerTunnel.InvalidateMachine, WarmPeerMetadata: peerTunnel.WarmMachines, NativeTransport: peerTunnel.NativeTransport,
					RelayInventory: func(ctx context.Context) (localapi.RelayInventory, error) {
						nodes, err := peerTunnel.NativeRelayCandidates(ctx)
						if err != nil {
							return localapi.RelayInventory{}, err
						}
						rtts, probedAt := peerTunnel.NativeRelayLatencies()
						if time.Since(probedAt) > relayInventoryProbeMaxAge {
							// No fresh probe (the watcher has not run yet): measure now rather than show a reachable relay as unavailable.
							probe, cancel := context.WithTimeout(ctx, netlatency.ProbeTimeout+time.Second)
							newRelayWatcher(func(context.Context) ([]tailnet.RegionalNode, error) { return nodes, nil }, peerTunnel.ObserveRelayLatencies, nil).Once(probe)
							cancel()
							rtts, probedAt = peerTunnel.NativeRelayLatencies()
						}
						inventory := localapi.RelayInventory{Schema: localapi.RelayInventorySchemaV1, Candidates: make([]localapi.RelayCandidate, 0, len(nodes))}
						for _, node := range nodes {
							state := "unavailable"
							if node.State == "ready" {
								state = "ready"
							}
							candidate := localapi.RelayCandidate{NodeID: node.NodeID, Region: node.Region, State: state, ObservedAt: node.ObservedAt, ExpiresAt: node.ExpiresAt, Roles: node.Roles, Transports: node.Transports}
							if rtt, ok := rtts[node.NodeID]; ok && rtt > 0 && rtt <= time.Minute && !probedAt.IsZero() {
								candidate.RTTMillis, candidate.ProbedAt = max(1, rtt.Milliseconds()), probedAt.Unix()
							}
							inventory.Candidates = append(inventory.Candidates, candidate)
						}
						return inventory, nil
					},
				})
			})
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func privilegedHostServiceCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "__runtime-host-service",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(command *cobra.Command, args []string) error {
			code := hostruntimecmd.ExecuteHostService(command.Context(), args, command.ErrOrStderr())
			if code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

func configRuntimeCommand() *cobra.Command {
	command := &cobra.Command{
		Use:    "__runtime-config",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		RunE: func(command *cobra.Command, _ []string) error {
			stateRoot, err := command.Flags().GetString("state-root")
			if err != nil {
				return err
			}
			stateRoot, err = resolveWindowsConfigStateRoot(stateRoot)
			if err != nil {
				return err
			}
			if stateRoot == "" {
				stateRoot = os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT")
			}
			if stateRoot == "" {
				stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
				if err != nil {
					return err
				}
			}
			handled, err := enterWindowsConfigService(stateRoot)
			if err != nil {
				return err
			}
			if handled {
				return nil
			}
			store, err := identity.Open(identity.Config{StateRoot: stateRoot})
			if err != nil {
				return fmt.Errorf("open machine identity: %w", err)
			}
			registration, err := store.Registration()
			if err != nil {
				return fmt.Errorf("load machine registration: %w", err)
			}
			homeRoot, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			hosts := []string{"github.com"}
			if raw := strings.TrimSpace(os.Getenv("PAPERBOAT_CONFIG_REPOSITORY_HOSTS")); raw != "" {
				hosts = strings.Split(raw, ",")
			}
			return hostruntimeentry.RunConfigWorker(command.Context(), hostruntimeentry.ConfigWorkerConfig{
				ControlURL: registration.ServerURL, StateRoot: stateRoot, HomeRoot: filepath.Clean(homeRoot),
				RepositoryHosts: hosts,
			})
		},
		SilenceUsage: true, SilenceErrors: true,
	}
	command.Flags().String("state-root", "", "runtime state directory")
	return command
}

func runtimeIdentityStore() (*identity.Store, error) {
	stateRoot := os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT")
	var err error
	if stateRoot == "" {
		stateRoot, err = helperconfig.DefaultStateRoot(os.Getenv)
		if err != nil {
			return nil, err
		}
	}
	return identity.Open(identity.Config{StateRoot: stateRoot})
}

func configuredMachineID() (string, error) {
	store, err := runtimeIdentityStore()
	if err != nil {
		return "", err
	}
	registration, err := store.Registration()
	if err != nil {
		return "", err
	}
	if registration.MachineID == "" {
		return "", errors.New("Paperboat machine registration is invalid")
	}
	return registration.MachineID, nil
}

func configPathFlag(command *cobra.Command) string {
	value, _ := command.Flags().GetString("config")
	return value
}

func sessionOwnerRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-session-owner", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"session-owner"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

func carrierRuntimeCommand() *cobra.Command {
	return &cobra.Command{Use: "__runtime-carrier", Hidden: true, DisableFlagParsing: true, RunE: func(command *cobra.Command, args []string) error {
		code := hostruntimecmd.Execute(command.Context(), append([]string{"carrier"}, args...), command.InOrStdin(), command.OutOrStdout(), command.ErrOrStderr())
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}, SilenceUsage: true, SilenceErrors: true}
}

// controlHost is the control plane's host, with its port, as it appears in request URLs.
func controlHost(serverURL string) string {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return ""
	}
	return parsed.Host
}

// loadDaemonConfig reads the saved configuration and applies the --server override.
func loadDaemonConfig(command *cobra.Command) (*config.Config, error) {
	cfg, err := config.Load(configPathFlag(command))
	if err != nil {
		return nil, err
	}
	if server, _ := command.Flags().GetString("server"); strings.TrimSpace(server) != "" {
		if cfg.ServerURL, err = config.NormalizeServerURL(server); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(cfg.ServerURL) == "" {
		cfg.ServerURL = buildinfo.DefaultServerURL
	}
	return cfg, nil
}

// enrolledConfig waits until this computer is enrolled and returns the configuration to run with and the
// machine id. Enrollment rewrites the configuration (a headless computer switches to the protected file
// credential store), so it is read again after every wait: a daemon started before pairing that kept the
// configuration it read then failed every control-plane call ("Control plane is unavailable") until restarted.
func enrolledConfig(load func() (*config.Config, error), machineID func() (string, error), wait func(*config.Config) error) (*config.Config, string, error) {
	cfg, err := load()
	if err != nil {
		return nil, "", err
	}
	id, err := machineID()
	for errors.Is(err, os.ErrNotExist) {
		if err = wait(cfg); err != nil {
			return nil, "", err
		}
		if cfg, err = load(); err != nil {
			return nil, "", err
		}
		id, err = machineID()
	}
	if err != nil {
		return nil, "", err
	}
	return cfg, id, nil
}
