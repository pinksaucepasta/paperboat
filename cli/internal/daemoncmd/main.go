package daemoncmd

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync/atomic"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	leaseruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnellease"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/lanroute"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/recipekey"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/spf13/cobra"
)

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
	root.Short = "Take this machine online or offline and show Paperboat's state"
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
	root.RunE = func(command *cobra.Command, args []string) error {
		foreground, _ := command.Flags().GetBool("foreground")
		var code int
		if foreground && len(args) > 0 {
			// pb daemon --foreground -- <command…>: the container's app runs as a child with the recipe ENV.
			code = foregroundWithChild(command, args)
		} else {
			code = runPaperboatd(command.Context(), command, foreground)
		}
		if code != 0 {
			return exitCodeError{code: code}
		}
		return nil
	}
	root.AddCommand(hostChildCommand())
	root.AddCommand(sessionsChildCommand())
	root.AddCommand(userDirCommand())
	root.AddCommand(bootstrapRuntimeCommand())
	root.AddCommand(windowsSSHDServiceCommand())
	root.AddCommand(consoleModeQueryCommand())
	root.AddCommand(runDaemonCommand())
	root.AddCommand(lifecycleCommands()...)
	return root
}

func foregroundWithChild(command *cobra.Command, argv []string) int {
	f := foregroundRecipeEnv(command)
	f.argv = argv
	f.service = func(ctx context.Context) int {
		return paperboatdRun(ctx, command, true)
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

// ExitCodeError lets pb's final classifier see that a runtime command's exit status already had its owner: the failure
// was printed and reported where it happened.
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

// paperboatdRun is runPaperboatd; tests replace it.
var paperboatdRun = runPaperboatd

func localDaemonCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "daemon",
		Hidden: true,
		Args:   commandArgs(cobra.NoArgs),
		// pb daemon is paperboatd; the local daemon runs only inside the host child (pb daemon __host).
		RunE: func(command *cobra.Command, _ []string) error {
			if code := paperboatdRun(command.Context(), command, false); code != 0 {
				return exitCodeError{code: code}
			}
			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
	}
}

// runLocalDaemonService is the local daemon (sign-in, inventory, outgoing connections, the work socket). It runs only
// as a part of the host child (pb daemon __host) until ctx ends; hooks add the host child's work-socket routes.
func runLocalDaemonService(ctx context.Context, command *cobra.Command, hooks localDaemonHooks) (resultErr error) {
	paths, err := currentLocalDaemonPaths()
	if err != nil {
		return err
	}
	cfg, machineID, err := enrolledConfig(func() (*config.Config, error) { return loadDaemonConfig(command) }, enrolledMachineID, func(cfg *config.Config) error {
		return runAwaitingEnrollment(ctx, cfg, paths, hooks)
	})
	if err != nil {
		return err
	}
	authSource, err := sessionauth.NewSource(cfg)
	if err != nil {
		return err
	}
	authSource = authSource.WithContext(ctx)
	source := &localdaemon.AuthenticatedMachineSource{ServerURL: cfg.ServerURL, Auth: authSource, SourceMachineID: machineID}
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
	controlTransport := &controlbackoff.Transport{Base: errorreport.ReferenceTransport(peerHTTPTransport, cfg.ServerURL), Host: controlHost(cfg.ServerURL)}
	source.HTTPClient, source.Maintenance = &http.Client{Transport: controlTransport}, controlTransport.Maintenance
	// Without the daemon's own backoff: what a person asks for is sent at once, as it is without the daemon.
	serverRelay, err := localapi.NewServerRelay(cfg.ServerURL, peerHTTPTransport)
	if err != nil {
		return err
	}
	// steps is the daemon's one step tracker: failing start steps and loops show in pb status and pb doctor.
	steps := health.New(buildinfo.Version, nil, nil)
	authorityHealth := func(err error) {
		if err == nil {
			steps.Set(localdaemon.StepPeerAuthority, health.Ready, "", 0)
		} else {
			steps.Fail(localdaemon.StepPeerAuthority, err, 0)
		}
	}
	// Set once the event stream exists (below); a computer without a machine identity has none.
	var changesHeard atomic.Pointer[machineevents.Hub]
	hearsChanges := func() bool { hub := changesHeard.Load(); return hub == nil || hub.Healthy() }
	peerTunnel, err := tunnel.NewPeerTerminalTunnel(tunnel.PeerTerminalConfig{Issuer: cfg.ServerURL, Store: store, Auth: authSource, TLS: transportConfig.TLSConfig, HTTPClient: &http.Client{Transport: controlTransport}, OutputQueueChunks: cfg.Connect.TerminalOutputQueueChunks, AuthorityHealth: authorityHealth, HearsChanges: hearsChanges, LocalMachineID: machineID})
	if err != nil {
		return err
	}
	defer func() {
		resultErr = shutdownCleanupFailure(ctx, resultErr, peerTunnel.Close())
	}()
	if profileErr == nil {
		// Peers learn this daemon's identity before its first command, so a failed registration is
		// retried with backoff until it succeeds instead of waiting for that command.
		go func() {
			_ = steps.Retry(ctx, localdaemon.StepRegisterNetwork, registerNetworkFirstRetry, registerNetworkMaximumRetry, func(ctx context.Context) error {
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
	access, accessErr := leaseruntime.NewNativePrivateTCPAccess(leaseruntime.NativePrivateTCPAccessConfig{Grants: issuer, DialSession: peerTunnel.DialPrivateSession, DialKnown: peerTunnel.DialPrivateKnown, DialPackets: peerTunnel.DialPrivatePackets})
	if accessErr != nil {
		return accessErr
	}
	// The one LAN route table: published services and subnet hosts, for the local listeners, the browser gateway and ssh,
	// and the exit node, for the PAC + proxy. The viewer snapshot and the exit selection fill it.
	lan := lanroute.NewRouter(access.DialLAN).WithPackets(access.OpenLANPackets)
	observeServices, exitNodes := feedLANRoutes(paths.StateRoot, lan)
	coordinatorConfig.ObserveServices = observeServices
	coordinatorConfig.ServicesMoved = lan.SetMoved
	coordinatorConfig.LAN = lan
	coordinatorConfig.ReportReconcileError = func(err error) {
		if _, writeErr := fmt.Fprintf(command.ErrOrStderr(), "Paperboat could not reconcile local machine access: %s. Run `pb doctor`, then retry.\n", localdaemon.LocalAccessCause(err)); writeErr != nil {
			errorreport.Current().ObserveFailure(ctx, "paperboat-daemon", "connect", "lifecycle", "local_access_failed", writeErr)
		}
	}
	coordinatorConfig.DialMachine = access.DialMachine
	coordinatorConfig.BlockedPort = access.BlockedPort
	coordinatorConfig.DialService = lan.OpenService
	coordinatorConfig.OpenMachinePackets = access.OpenMachinePackets
	coordinatorConfig.OpenServicePackets = lan.OpenServicePackets
	coordinatorConfig.ConnectNameClient = func(ctx context.Context) (guardedNameClient, error) {
		return machineguard.Connect(ctx, machineguard.DefaultSocket())
	}
	coordinator, err := NewCoordinator(coordinatorConfig)
	if err != nil {
		return err
	}
	if managedConfig != nil {
		managedConfig.MachineDomains = coordinator.MachineDomains
		managedConfig.ShortHosts = lan.Short
	}
	if err = coordinator.Start(ctx); err != nil {
		return err
	}
	defer func() {
		resultErr = shutdownCleanupFailure(ctx, resultErr, coordinator.Stop())
	}()
	fileTransfers, err := localdaemon.NewFileTransferBroker(peerTunnel)
	if err != nil {
		return err
	}
	return runWithCoordinatorFailure(ctx, coordinator.Errors(), func(ctx context.Context) error {
		latency := &nodeLatency{machineID: source.SourceMachineID, relays: peerTunnel.NativeRelayCandidates, inUse: peerTunnel.NativeRelaysInUse,
			observe: peerTunnel.ObserveRelayLatencies, latest: peerTunnel.NativeRelayLatencies, wake: peerTunnel.NativeRelayProbeWake}
		var report *netlatency.Reporter
		// A machine with a worker is reported by the worker, signed in or not; a computer that is no machine has nothing to report for.
		if source.SourceMachineID != "" && !daemonHasWorker() {
			report = newRelayLatencyReporter(cfg.ServerURL, source.SourceMachineID, controlTransport, func(ctx context.Context) (config.Credential, error) {
				return authSource.WithContext(ctx).Credential()
			})
		}
		relayWatch := latency.watcher(report)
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
		if source.SourceMachineID != "" {
			changesHeard.Store(events.hub)
		}
		inventoryEvents := events.hub.Subscribe(machineevents.TopicInventory)
		accessEvents := events.hub.Subscribe(machineevents.TopicMachineAccess)
		presenceEvents := events.hub.Subscribe(machineevents.TopicPresence)
		inboxEvents := events.hub.Subscribe(machineevents.TopicTeamInbox) // the menu bar app's Inbox counts
		servicesEvents := events.hub.Subscribe(machineevents.TopicMachineServices)
		recipeEvents := events.hub.Subscribe(machineevents.TopicRecipe)
		environmentEvents := events.hub.Subscribe(machineevents.TopicInventory) // a new machine may have ENV to get
		networkEvents := events.hub.Subscribe(machineevents.TopicPeerNetwork)   // mesh joins move it too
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
		if profileErr == nil {
			go deliverEnvironment(ctx, pbRunner(cfg.Path()), environmentEvents.Changed())
		}
		go refreshMachineServices(ctx, steps, coordinator, machineServicesFetcher(cfg.ServerURL, authSource, controlTransport), servicesEvents.Changed(), coordinator.ServicesNudge())
		// Only a machine paired from a recipe has a recipe key file; no file, no recipe loop or step.
		if _, isRecipe, _ := recipekey.Load(cfg.Path()); isRecipe && source.SourceMachineID != "" {
			machineID := source.SourceMachineID
			server := recipeClients(cfg.ServerURL, machineID, authSource, controlTransport)
			machineSource, _ := configsync.DefaultMachineSourcePath()
			applier := &recipeApplier{statePath: recipeStatePath(cfg.Path()), machineID: machineID, machine: func() string { return recipeMachineName(paths.StateRoot, machineID) }, machineSource: machineSource, run: pbRunner(cfg.Path()), removeEnv: removeMachineRecipeEnv,
				linkTunnel: server.linkTunnel, configRepository: server.configRepository}
			go refreshRecipe(ctx, steps, applier, cfg.Path(), server.fetch, server.report, recipeEvents.Changed())
			go func() {
				defer safego.Report()
				refreshRecipeEnvironment(ctx, applier, recipeEnvRefreshInterval)
			}()
		}
		teamShared := &teamSharedMachines{}
		// The menu bar app shows the account from this daemon's snapshot: the workspaces and machines of the team
		// lookup below, the signed-in profile, the cached console address and each workspace's waiting Team Inbox
		// requests and the account's "Hide my email" (the only added reads, with a full refresh or an Inbox change, and
		// only on a computer with the app).
		source.Account = func(ctx context.Context, readInbox bool) (*localapi.AccountStatus, error) {
			if !menuBarAppInstalled() {
				return nil, nil
			}
			profile, err := store.Load(cfg.ServerURL)
			if err != nil {
				return nil, err
			}
			credential, err := authSource.WithContext(ctx).Credential()
			if err != nil {
				return nil, err
			}
			scoped := func(workspace string) (*api.Client, error) {
				client := api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport})
				return client, client.SetWorkspace(workspace)
			}
			console := ""
			if coordinatorConfig.ConsoleURL != nil {
				console = strings.TrimRight(coordinatorConfig.ConsoleURL(ctx), "/")
			}
			account, err := teamShared.account(ctx, profile.Account, console, readInbox, scoped)
			if account != nil { // this computer is no exit node of its own
				account.ExitNodes = slices.DeleteFunc(exitNodes(), func(node localapi.ExitNode) bool { return node.ID == source.SourceMachineID })
			}
			return account, err
		}
		reconciler := &inventoryReconciler{
			credential: func(ctx context.Context) (config.Credential, error) { return authSource.WithContext(ctx).Credential() },
			client: func(credential config.Credential) *api.Client {
				return api.New(cfg.ServerURL, credential, &http.Client{Transport: controlTransport})
			},
			teams: teamShared, coordinator: coordinator,
			workspace: func() (string, error) { return activeWorkspace(cfg, store) },
		}
		return runLocalDaemon(ctx, hooks, localdaemon.DaemonConfig{
			MachineEvents: events.receive, Measure: latency.measure, InventoryEvents: inventoryEvents, AccessEvents: accessEvents, PresenceEvents: presenceEvents, InboxEvents: inboxEvents, LocalAccessChanged: coordinator.LocalAccessChanged(), Steps: steps,
			CredentialsEnded: func() bool {
				_, err := authSource.Credential()
				ended := localdaemon.AuthenticationRequired(err)
				if ended {
					go peerTunnel.ReleaseNative() // the engine stops reconnecting paths it can no longer authorize
				}
				return ended
			},
			ServerRelay: serverRelay, Paths: paths, Source: source, ManagedSSH: managedConfig, IssuePeerStream: source.IssuePeerStream,
			LAN:      lan,
			OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
			SharedSSHMachines: teamShared.sshMachines,
			ReconcileMachines: reconciler.reconcile, ApplyWorkspace: reconciler.applyWorkspace,
			OpenPeerStream: refuseOfflineInMaintenance(controlTransport.Maintenance, localdaemon.TunnelPeerStreamOpener(ctx, peerTunnel)), ProbePeer: localdaemon.TunnelPeerProbe(peerTunnel), InspectorRequest: localdaemon.TunnelInspectorRequest(peerTunnel), FileTransfers: fileTransfers, InvalidatePeerAuthority: peerTunnel.InvalidateMachine, WarmPeerMetadata: peerTunnel.WarmMachines, NativeTransport: peerTunnel.NativeTransport,
			RelayInventory: func(ctx context.Context) (localapi.RelayInventory, error) {
				nodes, err := peerTunnel.NativeRelayCandidates(ctx)
				if err != nil {
					return localapi.RelayInventory{}, err
				}
				rtts, probedAt := peerTunnel.NativeRelayLatencies()
				if time.Since(probedAt) > probeMaxAge {
					// No fresh probe (the watcher has not run yet): measure now rather than show a reachable relay as unavailable.
					probe, cancel := context.WithTimeout(ctx, netlatency.ProbeTimeout+time.Second)
					latency.watcher(nil).Once(probe)
					cancel()
					rtts, probedAt = peerTunnel.NativeRelayLatencies()
				}
				measured := latency.targets(nodes)
				inventory := localapi.RelayInventory{Schema: localapi.RelayInventorySchemaV1, Candidates: make([]localapi.RelayCandidate, 0, len(nodes))}
				for _, node := range nodes {
					state := "unavailable"
					if node.State == "ready" {
						state = "ready"
					}
					candidate := localapi.RelayCandidate{NodeID: node.NodeID, Region: node.Region, State: state, ObservedAt: node.ObservedAt, ExpiresAt: node.ExpiresAt, Roles: node.Roles, Transports: node.Transports,
						Unmeasured: !slices.ContainsFunc(measured, func(t netlatency.Target) bool { return t.NodeID == node.NodeID })}
					if rtt, ok := rtts[node.NodeID]; ok && rtt > 0 && rtt <= time.Minute && !probedAt.IsZero() {
						candidate.RTTMillis, candidate.ProbedAt = max(1, rtt.Milliseconds()), probedAt.Unix()
					}
					inventory.Candidates = append(inventory.Candidates, candidate)
				}
				return inventory, nil
			},
		})
	})
}

func runtimeStateRoot() (string, error) {
	if stateRoot := os.Getenv("PAPERBOAT_RUNTIME_STATE_ROOT"); stateRoot != "" {
		return stateRoot, nil
	}
	return helperconfig.DefaultStateRoot(os.Getenv)
}

func runtimeIdentityStore() (*identity.Store, error) {
	stateRoot, err := runtimeStateRoot()
	if err != nil {
		return nil, err
	}
	return identity.Open(identity.Config{StateRoot: stateRoot})
}

// enrolledRegistration is this computer's registration once its enrollment finished, else os.ErrNotExist. The
// registration is written before the runtime identity: a pairing killed between them left hostd starting without an
// identity, ending the host child again and again, and no later pairing reached it.
func enrolledRegistration() (identity.Registration, error) {
	stateRoot, err := runtimeStateRoot()
	if err != nil {
		return identity.Registration{}, err
	}
	store, err := runtimeIdentityStore()
	if err != nil {
		return identity.Registration{}, err
	}
	registration, err := store.Registration()
	if err != nil {
		return identity.Registration{}, err
	}
	if _, err := os.Lstat(filepath.Join(stateRoot, enrollment.RuntimeIdentityFile)); err != nil {
		return identity.Registration{}, err
	}
	return registration, nil
}

func configuredMachineID() (string, error) {
	registration, err := enrolledRegistration()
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

// menuBarAppInstalled: paperboatd placed the menu bar app on this computer (hostinstall.EnsureTray).
func menuBarAppInstalled() bool {
	_, err := os.Stat(hostinstall.TrayExecutable())
	return err == nil
}

// refuseOfflineInMaintenance keeps a command from starting a session by the host's own rules while the server is under
// maintenance. An open terminal that attaches again goes on.
func refuseOfflineInMaintenance(maintenance func(context.Context) error, open func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error)) func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error) {
	return func(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
		if request.Offline {
			if err := maintenance(ctx); err != nil {
				return nil, err
			}
		}
		return open(ctx, peer, request)
	}
}
