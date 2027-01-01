//go:build darwin || linux || windows

package runtime

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/shared/backoff"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	"github.com/google/uuid"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	clientconfig "github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/dnsfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/availability"
	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configsync"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/controlbackoff"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/inspectorapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/inspectorauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machinecontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/offlineaudit"
	peeridentityenrollment "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/peeridentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/process"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	hosttelemetry "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/telemetry"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/tunnelmanager"
	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/shared/httptransport"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

var (
	ErrProductionInvalid          = errors.New("invalid production host configuration")
	ErrManagedSSHUnavailable      = errors.New("managed SSH host authority is unavailable")
	errEnvironmentEndpointPending = errors.New("environment endpoint enrollment is pending")
)

// hostRenewalTopics wake the host engine's signed-network renewal: peer_network alone, which a machine entering or
// leaving the mesh moves too (migration 373). Inventory (renames, capabilities, leases anywhere in the account) once
// woke every endpoint of an 89-machine account about every 36 s (FIX-PERF-SERVER, 2026-11-16).
var hostRenewalTopics = []machineevents.Topic{machineevents.TopicPeerNetwork}

type productionClock struct{}

func (productionClock) Now() time.Time { return serverclock.Now().UTC() }

func newProductionHost(ctx context.Context, version string, environ func(string) string, ownerDependencies ...HostDependencies) (*Host, error) {
	if environ == nil {
		return nil, ErrProductionInvalid
	}
	var nativeDispatch *server.NativeDispatchConfig
	var nativeWorkerEpoch uint64
	if len(ownerDependencies) != 0 {
		nativeDispatch = ownerDependencies[0].NativeDispatch
		nativeWorkerEpoch = ownerDependencies[0].NativeWorkerEpoch
	}
	runtimeConfig, err := runtimeconfig.FromEnv(version, environ)
	if err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	bootState, recoveryExitSignal, err := recordWorkerBoot(runtimeConfig.StateRoot)
	if err != nil {
		return nil, err
	}
	metrics, err := hosttelemetry.NewRegistry(hosttelemetry.DefaultDescriptors())
	if err != nil {
		return nil, err
	}
	_ = metrics.Record("paperboat_runtime_restart_total", float64(bootState.Generation), nil)
	healthTracker, err := NewHostHealthTracker()
	if err != nil {
		return nil, err
	}
	lazyBoot, err := uuid.NewRandom()
	if err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	lazyBootID := "process_" + lazyBoot.String()
	lazyStartedAt := time.Now().UTC()
	controlURL, err := validatedControlURL(environ("PAPERBOAT_CONTROL_URL"))
	if err != nil {
		return nil, err
	}
	issuer := strings.TrimRight(valueOrRuntime(environ("PAPERBOAT_CONTROL_ISSUER"), controlURL.String()), "/")
	openControlAddresses(runtimeConfig.StateRoot)
	transport, err := productionTransport(environ("PAPERBOAT_CONTROL_CA_FILE"), environ)
	if err != nil {
		return nil, err
	}
	// Every control-plane loop shares this transport, so a computer removed from the account asks the
	// control plane about its identity rarely instead of once per loop iteration.
	// The watch is outermost: the ENV lookup asks the transport it was given whether the control plane is known down.
	brake := &controlbackoff.Transport{Base: errorreport.ReferenceTransport(transport, controlURL.String()), Host: controlURL.Host}
	transport = &controlWatch{next: brake}
	operationID := func() (string, error) {
		id, err := uuid.NewRandom()
		if err != nil {
			return "", err
		}
		return "operation_" + id.String(), nil
	}
	renewingTokens, err := enrollment.NewRenewingTokenSource(enrollment.RenewingTokenConfig{ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport, RenewBefore: 10 * time.Minute, Timeout: 15 * time.Second, OperationID: operationID, Metrics: metrics})
	if err != nil {
		return nil, err
	}
	if _, loadErr := enrollment.LoadRuntimeIdentityForRenewal(runtimeConfig.StateRoot, serverclock.Now().UTC()); loadErr != nil {
		enrollmentClient, clientErr := enrollment.NewClient(transport, 15*time.Second)
		if clientErr != nil {
			return nil, clientErr
		}
		enrollmentConfig := enrollment.Config{
			ControlURL: controlURL.String(), ControlCAFile: environ("PAPERBOAT_CONTROL_CA_FILE"),
			StateRoot: runtimeConfig.StateRoot,
		}
		grantName := valueOrRuntime(environ("PAPERBOAT_ENROLLMENT_CREDENTIAL_ENV"), "PAPERBOAT_ENROLLMENT_CREDENTIAL")
		if !safeProductionEnvironmentName(grantName) {
			return nil, ErrProductionInvalid
		}
		enrollmentConfig.EnrollmentCredential = environ(grantName)
		if enrollmentConfig.EnrollmentCredential == "" {
			return nil, loadErr
		}
		_, err = enrollmentClient.Enroll(ctx, enrollmentConfig)
		_ = os.Unsetenv(grantName)
		if err != nil {
			return nil, err
		}
	}
	identity, err := enrollment.LoadRuntimeIdentityForRenewal(runtimeConfig.StateRoot, serverclock.Now().UTC())
	if err != nil {
		return nil, err
	}
	// The enrolled identity is the one owner of the machine id; the registration below must agree with it.
	machineID := identity.MachineID
	identityStore, openErr := runtimeidentity.Open(runtimeidentity.Config{StateRoot: runtimeConfig.StateRoot})
	if openErr != nil {
		return nil, openErr
	}
	machineRegistration, registrationErr := identityStore.Registration()
	if registrationErr != nil || machineRegistration.MachineID != machineID || !filepath.IsAbs(machineRegistration.InboxPath) || filepath.Clean(machineRegistration.InboxPath) != machineRegistration.InboxPath {
		return nil, errors.Join(ErrProductionInvalid, registrationErr)
	}
	inboxPath := func() (string, error) {
		registration, err := identityStore.Registration()
		if err != nil || registration.MachineID != machineID {
			return "", errors.Join(ErrProductionInvalid, err)
		}
		return registration.InboxPath, nil
	}
	// Host enrollment uses the renewable helper token and proof for managed SSH.
	managedSSHIdentity := managedSSHIdentitySource(renewingMachineIdentity{tokens: renewingTokens, proofs: enrollment.ProofSource{StateRoot: runtimeConfig.StateRoot}})
	networkFingerprintSecret, err := identityStore.NetworkFingerprintSecret()
	if err != nil {
		return nil, err
	}
	defer clear(networkFingerprintSecret)
	peerEnrollment, err := peeridentityenrollment.New(peeridentityenrollment.Config{ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport, Timeout: 15 * time.Second}, managedSSHIdentity)
	if err != nil {
		return nil, err
	}
	if nativeDispatch == nil {
		if err := allowPendingPeerEnrollment(ctx, peerEnrollment); err != nil {
			return nil, err
		}
	}
	machineControlIdentity, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport})
	if err != nil {
		return nil, err
	}
	var managedEnvironment envinject.EnvironmentSource
	var runtimeLayers *layerEnvironmentService
	var environmentBootstrap Service
	if environmentInjectionEligible(machineRegistration) {
		runtimeLayers = newLayerEnvironmentService(runtimeConfig.StateRoot, controlURL, transport, machineRegistration, managedSSHIdentity, machineControlIdentity)
		managedEnvironment, environmentBootstrap = runtimeLayers, runtimeLayers
	}
	cache, err := productionJWKSCache(controlURL, transport, filepath.Join(runtimeConfig.StateRoot, "authorization", "jwks.json"))
	if err != nil {
		return nil, err
	}
	revocations := auth.NewRevocationCache()
	revocationRefresh, err := newRevocationRefreshService(controlURL.ResolveReference(&url.URL{Path: "/v1/helper-trust/revocations"}).String(), renewingTokens, enrollment.ProofSource{StateRoot: runtimeConfig.StateRoot}, operationID, revocations, transport, 15*time.Second)
	if err != nil {
		return nil, err
	}
	// Machine events wake the refreshes below when the server changes what they cache. The wait is a
	// 30 s request, so it gets its own renewable identity source instead of queueing behind the shared
	// one; every consumer still polls at its own interval whenever the wait loop is unhealthy.
	eventTokens, err := enrollment.NewRenewingTokenSource(enrollment.RenewingTokenConfig{ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport, RenewBefore: 10 * time.Minute, Timeout: 15 * time.Second, OperationID: operationID, Metrics: metrics})
	if err != nil {
		return nil, err
	}
	machineEvents, err := machineevents.New(machineevents.Config{ControlURL: controlURL.String(), Tokens: eventTokens, Proofs: enrollment.ProofSource{StateRoot: runtimeConfig.StateRoot}, OperationID: operationID, Transport: transport})
	if err != nil {
		return nil, err
	}
	if runtimeLayers != nil {
		runtimeLayers.watchMoves(machineEvents)
	}
	revocationRefresh.signIn, revocationRefresh.push = machineSignIn, pushHeldFiles
	// A rule that ends a held file or terminal moves the machine's config topic (teams policy_store.go). stored_files moves
	// when files this machine keeps for an offline computer can go there, or are not wanted any more.
	revocationRefresh.events = machineEvents.Subscribe(machineevents.TopicMachineAccess, machineevents.TopicConfig, machineevents.TopicStoredFiles)
	reachable := machineEvents.Recovered()
	authorizationRefresh := serviceGroup{machineEvents, newDaemonEventForwarder(machineEvents, machineID, pushDaemonEvents), &jwksRefreshService{cache: cache}, revocationRefresh}
	lanRequests := newLANRequestService(controlURL, transport, managedSSHIdentity, operationID, machineEvents)
	authorizationRefresh = append(authorizationRefresh, lanRequests)
	if nativeDispatch == nil {
		authorizationRefresh = append(authorizationRefresh, newPeerEnrollmentRuntimeService(peerEnrollment, 2*time.Second))
	}
	if environmentBootstrap != nil {
		authorizationRefresh = append(authorizationRefresh, environmentBootstrap)
	}
	verifier := auth.Verifier{Keys: cache, Clock: productionClock{}, Replays: auth.NewReplayCache(4096, productionClock{}), Revocations: revocations, ClockSkew: 30 * time.Second, RefreshTimeout: 2 * time.Second}
	credentialConfig := CredentialAuthConfig{InstallationGeneration: machineRegistration.InstallationGeneration, Issuer: issuer, EnvironmentID: identity.EnvironmentID, MachineID: machineID, HelperID: identity.HelperID, Verifier: verifier, Revocations: revocations}
	authorizer, err := NewCredentialAuthorizer(credentialConfig)
	if err != nil {
		return nil, err
	}
	browserTerminalAuthorizer, err := NewBrowserTerminalCredentialAuthorizer(credentialConfig)
	if err != nil {
		return nil, err
	}
	// No transfer is admitted until the authenticated heartbeat supplies policy.
	transferPolicy := &filetransfer.PolicyStore{}
	capabilityController := newMachineCapabilityController(nil)
	capabilityController.transfers = transferPolicy
	capabilityController.Persist(filepath.Join(runtimeConfig.StateRoot, "runtime", "machine-capabilities.json"), uint64(machineRegistration.InstallationGeneration))
	networkHandler, err := newNetworkChangeHandler(metrics)
	if err != nil {
		return nil, err
	}
	var networkChanges *networkChangeService
	if len(networkFingerprintSecret) >= 32 {
		networkChanges, err = newFingerprintingNetworkChangeService(networkFingerprintSecret, networkHandler.Handle)
	} else {
		networkChanges, err = newNetworkChangeService(networkHandler.Handle)
	}
	if err != nil {
		return nil, err
	}
	var runtimeObservation *runtimeObservationService
	resolver, resolverErr := availability.NewResolver(controlURL.ResolveReference(&url.URL{Path: "/v1/helper-runtime-policies/resolve"}).String(), renewingTokens, enrollment.ProofSource{StateRoot: runtimeConfig.StateRoot}, operationID, &http.Client{Transport: transport, Timeout: 10 * time.Second})
	if resolverErr != nil {
		return nil, resolverErr
	}
	hostClient, hostErr := newProductionAvailabilityHostClient(5 * time.Second)
	if hostErr != nil {
		return nil, hostErr
	}
	availabilityService, err := availability.NewService(resolver, hostClient, runtimeConfig.Limits.HeartbeatInterval, metrics)
	if err != nil {
		return nil, err
	}
	availabilityService.WatchPolicy(machineEvents.Subscribe(machineevents.TopicConfig))
	var machineServiceObserver *runtimeObservationSender
	{
		runtimeEndpoint := controlURL.ResolveReference(&url.URL{Path: "/v1/runtime-observations"}).String()
		scope := workerServiceScope()
		capabilities := []string{"file_receive", "tunnel_host", "terminal_host", "session_host", "keep_awake"}
		// Presence must not queue behind the work-plane token source. Managed
		// SSH, peer enrollment, and availability all share renewingTokens and a
		// single renewal mutex; when one of those calls is slow, a liveness
		// heartbeat can otherwise miss several 15-second ticks. Give the stable
		// observation service its own renewable source so its bounded request can
		// fail independently while the current identity remains shared on disk.
		observationTokens, observationTokensErr := enrollment.NewRenewingTokenSource(enrollment.RenewingTokenConfig{
			ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport,
			RenewBefore: 5 * time.Minute, Timeout: 15 * time.Second, OperationID: operationID, Metrics: metrics,
		})
		if observationTokensErr != nil {
			return nil, observationTokensErr
		}
		updaterClient := adminUpdateState{}
		sender := &runtimeObservationSender{recorded: make(chan struct{}), endpoint: runtimeEndpoint, tokens: observationTokens, proofs: enrollment.ProofSource{StateRoot: runtimeConfig.StateRoot}, operationID: operationID, environmentID: identity.EnvironmentID, machineID: machineID, reporterVersion: version, reporterSHA256: executableSHA256(), client: &http.Client{Transport: errorreport.TransportOperation(transport, controlURL.String(), "runtime_observation"), Timeout: 10 * time.Second, CheckRedirect: rejectRuntimePolicyRedirect}, availability: updateHealthAvailability{availabilityService, updaterClient}, receiptPath: ServerHeartbeatReceiptPath(runtimeConfig.StateRoot), machineServicesNoticePath: filepath.Join(runtimeConfig.StateRoot, "runtime", MachineServicesNoticeFile), installationGeneration: uint64(machineRegistration.InstallationGeneration), workerGeneration: bootState.Generation, osBootID: bootState.OSBootID, lazyBootID: lazyBootID, lazyStartedAt: lazyStartedAt, serviceScope: scope, transferPolicy: transferPolicy, capabilitiesController: capabilityController, capabilities: capabilities}
		// Revoked access, a withdrawn port, a moved route or a policy change drops every remembered grant at once.
		sender.machineServiceGrants.changed = machineEvents.Subscribe(machineevents.TopicMachineAccess, machineevents.TopicMachineServices, machineevents.TopicPrivateRoutes, machineevents.TopicConfig).Changed()
		sender.takeOverMachineServices(machineServicesHandoverPath(runtimeConfig.StateRoot), environ(TakeoverEnv) != "")
		machineServiceObserver = sender
		if runtimeLayers != nil {
			sender.layers = runtimeLayers
		}
		sender.updater = updaterClient
		// The response of this POST carries the policies the server sets (machine services, transfer, capabilities, availability,
		// recording): the topics of what they are made of (settings, rules, teams and members, private TCP tunnels) send an
		// observation at once, otherwise it is an hourly heartbeat plus a send on change.
		ownerStoppedFile, goodbyeFile := environ(OwnerStoppedFileEnv), environ(GoodbyeFileEnv)
		runtimeObservation = &runtimeObservationService{sender: sender, interval: 10 * time.Second, heartbeat: runtimeObservationHeartbeat, timeout: 10 * time.Second,
			ownerStopped: func() bool {
				return ownerStoppedFile != "" && hostdproto.OwnerStoppedAt(ownerStoppedFile) || goodbyeFile != "" && hostdproto.OwnerStoppedAt(goodbyeFile)
			},
			wake:         machineEvents.Subscribe(machineevents.TopicConfig, machineevents.TopicRecordingPolicy, machineevents.TopicMachineAccess, machineevents.TopicTunnels).Changed(),
			servicesWake: machineEvents.Subscribe(machineevents.TopicMachineServices).Changed()}
	}
	workspaceRoot := environ("PAPERBOAT_WORKSPACE_ROOT")
	if strings.TrimSpace(workspaceRoot) == "" {
		workspaceRoot, err = os.UserHomeDir()
		if err != nil {
			return nil, errors.Join(ErrProductionInvalid, errors.New("resolve machine home workspace"), err)
		}
	}
	agentShell, err := validatedMachineShell(environ("PAPERBOAT_SHELL"))
	if err != nil {
		return nil, err
	}
	agentEnvironment, err := process.BaseEnvironment(agentShell)
	if err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	shutdownTimeout := 30 * time.Second
	if err := validateMachineWorkspace(workspaceRoot); err != nil {
		return nil, err
	}
	listen := strings.TrimSpace(environ(ListenAddressEnv))
	if !LoopbackAddress(listen) {
		return nil, errors.Join(ErrProductionInvalid, errors.New("hostd passed no runtime loopback address"))
	}
	localControlToken, err := writeLocalControlToken(runtimeConfig.StateRoot)
	if err != nil {
		return nil, err
	}
	inspectorService, inspectorStore, inspectorRegistry, err := newInspectorService(controlURL.String(), runtimeConfig.StateRoot, transport)
	if err != nil {
		return nil, err
	}
	if err := writeWorkerLocal(runtimeConfig.StateRoot, listen); err != nil {
		return nil, err
	}
	offlineAudit, err := offlineaudit.Open(filepath.Join(runtimeConfig.StateRoot, "runtime", "offline-audit.json"), nil)
	if err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	offlineAuditUploads := newOfflineAuditService(offlineAudit, controlURL, machineID, runtimeConfig.StateRoot, transport, renewingTokens, operationID, reachable)
	runtimeService := serviceGroup{availabilityService, runtimeObservation, offlineAuditUploads}
	leaseAssembly, err := newProductionLeaseAssembly(productionLeaseAssemblyConfig{
		ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, MachineID: machineID, InstallationGeneration: machineRegistration.InstallationGeneration, BootID: lazyBootID, OSBootID: bootState.OSBootID,
		LocalControlToken: localControlToken, Transport: transport, RunContext: ctx,
		InspectorStore: inspectorStore, InspectorRegistry: inspectorRegistry,
		PrivateRoutesEvents: machineEvents.Subscribe(machineevents.TopicPrivateRoutes),
	})
	if err != nil {
		return nil, err
	}
	caSets := newManagedSSHCASets(cache, runtimeConfig.StateRoot)
	caSets.policyOn = capabilityController.managedSSHOn
	managedSSHHost, managedSSHService, err := newProductionManagedSSH(controlURL.String(), transport, machineRegistration, identityStore.Registration, managedSSHIdentity, caSets, uint64(bootState.Generation), nativeWorkerEpoch, capabilityController, machineEvents.Subscribe(machineevents.TopicMachineAccess), SSHSessionAudit(offlineAudit))
	if err != nil {
		return nil, err
	}
	if observed, ok := managedSSHService.(interface{ ServerUnreachable() bool }); ok {
		machineServiceObserver.sshUnreachable = observed.ServerUnreachable
	}
	comparisonHome, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	comparisonHosts := configsync.RepositoryHostsFromEnvironment(environ("PAPERBOAT_CONFIG_REPOSITORY_HOSTS"))
	comparison, err := productionConfigComparison(productionConfigSyncConfig{ControlURL: controlURL.String(), ControlHost: controlURL.Hostname(), RepositoryHosts: comparisonHosts, HomeRoot: resolvedDirectory(comparisonHome), StateRoot: resolvedDirectory(runtimeConfig.StateRoot), Identities: machineControlIdentity, Proofs: machineControlIdentity, OperationID: operationID, Transport: transport})
	if err != nil {
		return nil, err
	}
	dependencies := HostDependencies{ConfigCompare: comparison, Authorizer: authorizer, BrowserTerminalAuthorizer: browserTerminalAuthorizer, BrowserTerminalIdentity: func(identityCtx context.Context) (server.BrowserTerminalIdentity, error) {
		if err := identityCtx.Err(); err != nil {
			return server.BrowserTerminalIdentity{}, err
		}
		return productionBrowserTerminalIdentity(runtimeConfig.StateRoot, machineID, uint64(machineRegistration.InstallationGeneration))
	}, AuthorizationService: authorizationRefresh, NetworkMonitor: networkChanges, PrivateTCPAccess: leaseAssembly.PrivateTCPAccess(), CreateTunnel: leaseAssembly.createTunnel, PlanConfigSync: configPlanner(resolvedDirectory(comparisonHome), resolvedDirectory(runtimeConfig.StateRoot)), LeaseRecovery: leaseAssembly, LeaseOwnerSessions: leaseAssembly.OwnerSessionLeases(), RuntimeObservationService: runtimeService, Retire: runtimeObservation.Retire, RecordTerminalJoin: runtimeObservation.sender.RecordTerminalJoin, RecordExecEnd: ExecEndAudit(offlineAudit), ManagedEnvironment: managedEnvironment, Metrics: metrics, HealthTracker: healthTracker, LocalControlToken: localControlToken, Inspector: inspectorService, ManagedSSH: managedSSHHost, ManagedSSHService: managedSSHService, Capabilities: capabilityController}
	if descriptor := environ("PAPERBOAT_RUNTIME_LISTEN_FD"); descriptor != "" {
		dependencies.Listener = inheritedRuntimeListener(descriptor, listen)
	}
	var engineTunnels *runtimeattachment.EngineTunnels
	{
		// Not private_routes: it moves for every tunnel and route of the whole account, and the attachment answer holds
		// only this machine's edges, tunnels.
		attachment, attachErr := runtimeattachment.New(runtimeattachment.Config{ControlURL: controlURL.String(), StateRoot: runtimeConfig.StateRoot, Transport: transport, MachineID: machineID, WorkerGeneration: bootState.Generation, InstallationGeneration: uint64(machineRegistration.InstallationGeneration), ListenAddress: listen, Wake: machineEvents.Subscribe(machineevents.TopicTunnels).Changed(), EdgesChanged: machineEvents.Subscribe(machineevents.TopicEdges).Changed(), Recorded: runtimeObservation.sender.recorded, Measure: measureByDaemon})
		if attachErr != nil {
			return nil, attachErr
		}
		dependencies.RuntimeAttachmentService = attachment
		runtimeObservation.sender.carriers = attachment
		// Engine tunnels forward to their origins with the routes' TLS settings (custom CA, mTLS from
		// the origin-credentials store) and the daemon's shared inspector store and registry.
		prober, streams, originErr := tunnelmanager.NewOriginRuntime(tunnelmanager.CredentialStoreOriginSecretResolver{Store: clientconfig.FileSecretStore{Dir: filepath.Join(runtimeConfig.StateRoot, "origin-credentials")}}, listen)
		if originErr != nil {
			return nil, errors.Join(ErrProductionInvalid, originErr)
		}
		streams.Inspector, streams.Registry, streams.InspectorHTTP = inspectorStore, inspectorRegistry, inspectorService
		streams.Transport.InboxPath = inboxPath
		engineTunnels = &runtimeattachment.EngineTunnels{Service: attachment, Forwarder: *streams, Prober: prober, Keeper: leaseAssembly.keeper, Events: machineEvents.Subscribe(machineevents.TopicTunnels)}
	}
	lanAccess := newLANDialer(machineServiceObserver.nativePrivateGrant, machineID, machineServiceObserver.machineServicesBootID(), machineRegistration.InstallationGeneration)
	lanAccess.follows, lanAccess.movedFrom, lanAccess.reached, lanAccess.away = lanRequests.follows, lanRequests.movedFrom, lanRequests.reached, lanRequests.away
	privateUDP := lanAccess.openUDP(&tunnelmanager.UDPOrigins{})
	nativePrivateValidators := []productionNativePrivateValidator{machineServiceObserver.validateMachineService, lanAccess.validate}
	// Private access is open only while the policy leaves it on here: checked at admission and at every lease poll, so
	// turning it off also ends the connections that run (both dispatch paths use these validators).
	for index, validator := range nativePrivateValidators {
		nativePrivateValidators[index] = gateNativePrivate(capabilityController, validator)
	}
	dependencies.EngineTunnels = engineTunnels
	if nativeDispatch == nil {
		dependencies.NativePeerFactory = func(serve func(net.Conn) error, transferHandler http.Handler) (Service, error) {
			return newProductionNativePeerService(productionNativePeerConfig{maintenance: brake.Maintenance, controlURL: controlURL.String(), issuer: issuer, stateRoot: runtimeConfig.StateRoot, machineID: machineID, generation: uint64(machineRegistration.InstallationGeneration), process: uint32(bootState.Generation), transport: transport, identity: managedSSHIdentity, keys: cache, authorizer: authorizer, serve: serve, transfer: transferHandler, ssh: managedSSHHost, privateCurrent: productionNativeCurrent(nativePrivateValidators...), privateDial: lanAccess.Dial, privateUDP: privateUDP, inspector: http.HandlerFunc(inspectorService.ServeAuthenticatedHTTP), usage: dependencies.Bandwidth, offlineAudit: offlineAudit, networkEvents: machineEvents.Subscribe(hostRenewalTopics...)})
		}
	}
	if nativeDispatch != nil {
		dispatchConfig := *nativeDispatch
		dispatchConfig.Authorize = (&productionNativePeerService{config: productionNativePeerConfig{controlURL: controlURL.String(), transport: transport, identity: managedSSHIdentity, authorizer: authorizer, inspector: http.HandlerFunc(inspectorService.ServeAuthenticatedHTTP)}}).inspectorNetworkAuthorizer()
		dispatchConfig.Current = productionNativeCurrent(nativePrivateValidators...)
		dispatchConfig.DialPrivate = lanAccess.Dial
		dispatchConfig.OpenPrivateUDP = privateUDP
		dependencies.NativeDispatch = &dispatchConfig
	}
	usageControl := clientapi.New(controlURL.String(), clientconfig.Credential{}, &http.Client{Transport: transport, Timeout: 15 * time.Second})
	usageControl.SetMachineAuth(managedSSHIdentity)
	observeBandwidth := newBandwidthObservation(ctx)
	dependencies.Bandwidth, err = bandwidth.Open(filepath.Join(runtimeConfig.StateRoot, "bandwidth-usage.json"), usageControl, observeBandwidth)
	if err != nil {
		return nil, err
	}
	dependencies.FileTransfers = revocationRefresh.held.Store
	dependencies.StoredFiles = productionStoredFiles(controlURL, runtimeConfig.StateRoot, transport, managedSSHIdentity, machineRegistration, operationID, machineEvents)
	dependencies.RecordingControl = productionRecordingControl(controlURL, runtimeConfig.StateRoot, transport, renewingTokens, operationID, machineEvents, offlineAudit)
	if len(ownerDependencies) != 0 {
		dependencies.Sessions = ownerDependencies[0].Sessions
		dependencies.Executions = ownerDependencies[0].Executions
		dependencies.ReuseAgentToken = true
	}
	attached := make(chan struct{}, 1)
	runtimeObservation.attached = attached
	dependencies.AttachmentsChanged = func() {
		select {
		case attached <- struct{}{}:
		default:
		}
	}
	result, err := NewHost(ctx, HostConfig{Runtime: runtimeConfig, ListenAddress: listen, WorkspaceRoot: workspaceRoot, ShellPath: agentShell, AgentEnvironment: agentEnvironment, EnvironmentID: identity.EnvironmentID, MachineID: machineID, InboxPath: inboxPath, ShutdownTimeout: shutdownTimeout, RecoveryExitSignal: recoveryExitSignal, FileTransferPolicy: transferPolicy}, dependencies)
	if err == nil {
		capabilityController.SetReconciler(result.reconcileMachineCapabilities)
		runtimeObservation.sender.terminals = result.sessions // set before Run starts the observation loop
	}
	return result, err
}

// inheritedRuntimeListener adopts the loopback listener hostd binds and passes
// to every worker it starts, so neither a worker swap nor a hostd generation
// handover closes the port (connections queue instead of being refused).
func inheritedRuntimeListener(descriptor, listen string) ListenerFactory {
	return func() (net.Listener, error) {
		fd, err := strconv.Atoi(descriptor)
		if err != nil || fd < 3 || fd > 16 {
			return nil, errors.Join(ErrProductionInvalid, errors.New("invalid inherited runtime listener descriptor"))
		}
		file := os.NewFile(uintptr(fd), "runtime-listener")
		listener, err := net.FileListener(file)
		closeErr := file.Close()
		if err != nil {
			return nil, errors.Join(ErrProductionInvalid, errors.New("inherited runtime listener is not a listening socket"), err, closeErr)
		}
		if listener.Addr().String() != listen {
			return nil, errors.Join(ErrProductionInvalid, errors.New("inherited runtime listener is not bound to the runtime address"), listener.Close())
		}
		return listener, nil
	}
}

func environmentInjectionEligible(registration runtimeidentity.Registration) bool {
	return registration.MachineID != "" && registration.InstallationGeneration > 0
}

type managedSSHIdentitySource interface {
	Token(context.Context) (string, error)
	Proof(context.Context, string, string, string, []byte) ([]byte, error)
}

type managedSSHIdentityTokens interface {
	Token(context.Context) (string, error)
}

type managedSSHIdentityProofs interface {
	Proof(context.Context, string, string, string, []byte) ([]byte, error)
}

type renewingMachineIdentity struct {
	tokens managedSSHIdentityTokens
	proofs managedSSHIdentityProofs
}

func (s renewingMachineIdentity) Token(ctx context.Context) (string, error) {
	return s.tokens.Token(ctx)
}

func (s renewingMachineIdentity) Proof(ctx context.Context, operationID, method, path string, body []byte) ([]byte, error) {
	return s.proofs.Proof(ctx, operationID, method, path, body)
}

type managedSSHControlClient interface {
	ObserveManagedSSHHostKeys(context.Context, string, string, string, uint64, uint64, []string, []byte) (clientapi.ManagedSSHHostKeySet, error)
	ManagedSSHUserCAs(context.Context, string, string, uint64, []byte) (clientapi.ManagedSSHUserCAs, error)
}

func initializeProductionManagedSSHUnix(ctx context.Context, host *managedssh.Host, controlURL string, transport http.RoundTripper, registration runtimeidentity.Registration, identitySource managedSSHIdentitySource, caSets *managedSSHCASets, observationGeneration uint64, workerEpoch uint64, keyEvents *machineevents.Subscription) (Service, error) {
	if registration.MachineID == "" || registration.InstallationGeneration < 1 || registration.SSHPort == 0 || registration.SSHUser == "" || identitySource == nil {
		return nil, nil
	}
	var err error
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	targetGeneration := uint64(registration.InstallationGeneration)
	if workerEpoch != 0 {
		targetGeneration = workerEpoch
	}
	_, err = host.ReconcileTarget(probeCtx, targetGeneration, registration.SSHPort)
	cancel()
	if err != nil {
		return nil, errors.Join(ErrManagedSSHUnavailable, err)
	}
	publicKeys, err := readSSHHostPublicKeysUnix()
	if err != nil {
		return nil, errors.Join(ErrManagedSSHUnavailable, err)
	}
	if observationGeneration == 0 {
		return nil, errors.New("managed SSH observation generation is unavailable")
	}
	client := clientapi.New(controlURL, clientconfig.Credential{}, &http.Client{Transport: transport, Timeout: 15 * time.Second})
	account, err := user.Lookup(registration.SSHUser)
	if err != nil || !filepath.IsAbs(account.HomeDir) {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("managed SSH operating-system user is unavailable"), err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, errors.Join(ErrManagedSSHUnavailable, errors.New("managed SSH operating-system user identifier is invalid"), err)
	}
	reconciler := &managedSSHKeyReconciler{
		host: host, client: client, caSets: caSets, identity: identitySource, registration: registration,
		workerGeneration: observationGeneration, publicKeys: publicKeys, readPublicKeys: readSSHHostPublicKeysUnix, watchHostKeys: watchSSHHostKeys,
		home: account.HomeDir, ownerUID: uint32(uid), interval: 30 * time.Second, timeout: 10 * time.Second, events: keyEvents,
	}
	return reconciler, nil
}

func reconcileManagedSSHAuthorityWithOperations(ctx context.Context, client managedSSHControlClient, identitySource managedSSHIdentitySource, registration runtimeidentity.Registration, observationGeneration uint64, publicKeys []string, observeOperationID, keyOperationID string) (clientapi.ManagedSSHUserCAs, bool, error) {
	if ctx == nil || client == nil || identitySource == nil || registration.MachineID == "" || registration.InstallationGeneration < 1 || observationGeneration == 0 || len(publicKeys) == 0 {
		return clientapi.ManagedSSHUserCAs{}, false, ErrProductionInvalid
	}
	body, err := json.Marshal(map[string]any{"observation_generation": observationGeneration, "public_keys": publicKeys})
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	path := "/v1/machines/" + registration.MachineID + "/ssh-host-keys"
	proof, err := identitySource.Proof(ctx, observeOperationID, http.MethodPut, path, body)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	identityCredential, err := identitySource.Token(ctx)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	set, err := client.ObserveManagedSSHHostKeys(ctx, registration.MachineID, identityCredential, observeOperationID, uint64(registration.InstallationGeneration), observationGeneration, publicKeys, proof)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	// A pending set (the machine's host keys changed and wait for pb ssh trust-host) keeps the current client
	// keys from the server, so trust-host works at once (C066); clients refuse the changed host until then.
	// Any other state installs none. The keys are always the server's current list, so a revocation still
	// applies at once.
	if set.State != "active" && set.State != "pending" {
		return clientapi.ManagedSSHUserCAs{}, false, nil
	}
	keyBody := []byte("{}")
	keyPath := "/v1/machines/" + registration.MachineID + "/ssh-user-cas"
	keyProof, err := identitySource.Proof(ctx, keyOperationID, http.MethodPost, keyPath, keyBody)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	identityCredential, err = identitySource.Token(ctx)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	keySet, err := client.ManagedSSHUserCAs(ctx, registration.MachineID, identityCredential, uint64(registration.InstallationGeneration), keyProof)
	if err != nil {
		return clientapi.ManagedSSHUserCAs{}, false, err
	}
	return keySet, set.State == "active", nil
}

func readSSHHostPublicKeysUnix() ([]string, error) {
	paths := existingSSHHostPublicKeyPathsUnix()
	if len(paths) == 0 {
		return nil, errors.New("no SSH host public key is published")
	}
	// sshd's host keys are root's, or in user mode the user's own sshd's (usermode.SSHHostKeyDir).
	inventory, err := managedssh.ReadHostPublicKeys(paths, uint32(usermode.OwnerUID()))
	if err != nil {
		return nil, err
	}
	publicKeys := make([]string, len(inventory.Keys))
	for index := range inventory.Keys {
		publicKeys[index] = inventory.Keys[index].PublicKey
	}
	return publicKeys, nil
}

func existingSSHHostPublicKeyPathsUnix() []string {
	dir := usermode.SSHHostKeyDir()
	candidates := []string{
		filepath.Join(dir, "ssh_host_ed25519_key.pub"),
		filepath.Join(dir, "ssh_host_ecdsa_key.pub"),
		filepath.Join(dir, "ssh_host_rsa_key.pub"),
	}
	result := make([]string, 0, len(candidates))
	for _, path := range candidates {
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			result = append(result, path)
		}
	}
	return result
}

type peerEnrollmentEnsurer interface {
	Ensure(context.Context) error
}

type peerEnrollmentRuntimeService struct {
	enrollment peerEnrollmentEnsurer
	interval   time.Duration
	cancel     context.CancelFunc
	done       chan struct{}
}

func newPeerEnrollmentRuntimeService(enrollment peerEnrollmentEnsurer, interval time.Duration) *peerEnrollmentRuntimeService {
	return &peerEnrollmentRuntimeService{enrollment: enrollment, interval: interval, done: make(chan struct{})}
}

func (s *peerEnrollmentRuntimeService) Start(ctx context.Context) error {
	if s == nil || s.enrollment == nil || s.interval <= 0 || ctx == nil || s.cancel != nil {
		return ErrProductionInvalid
	}
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	go func() {
		defer close(s.done)
		_ = waitForPeerEnrollment(runCtx, s.enrollment, s.interval) // it reports its own failures
	}()
	return nil
}

func (s *peerEnrollmentRuntimeService) Shutdown(ctx context.Context) error {
	if s == nil || ctx == nil || s.cancel == nil {
		return ErrProductionInvalid
	}
	s.cancel()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// allowPendingPeerEnrollment runs the first peer identity registration. A pending approval or a
// transient control-plane failure (a DNS or network timeout, 408/429/5xx) does not stop the start:
// the enrollment runtime service retries it every few seconds. Exiting on one failed request failed
// the whole pair at "installing system services".
func allowPendingPeerEnrollment(ctx context.Context, enrollment peerEnrollmentEnsurer) error {
	// An enrolled machine starts from its stored certificate; the enrollment runtime service keeps refreshing it, so a
	// restart does not wait out the control plane's request timeout (10 s each in an outage).
	if stored, ok := enrollment.(interface{ CertificateCurrent() bool }); ok && stored.CertificateCurrent() {
		return nil
	}
	err := enrollment.Ensure(ctx)
	if err != nil && ctx.Err() == nil && !errors.Is(err, peeridentityenrollment.ErrPending) && transientNativePeerStart(err) {
		slog.Warn("machine endpoint registration failed; retrying in the background", "error", err)
		return nil
	}
	if !errors.Is(err, peeridentityenrollment.ErrPending) {
		return err
	}
	var pending *peeridentityenrollment.PendingError
	if errors.As(err, &pending) {
		slog.Warn("machine endpoint approval pending; relay connectivity remains available", "request_id", pending.RequestID, "safety_code", pending.SafetyCode, "expires_at", pending.ExpiresAt)
	}
	return nil
}

func runtimeEnvironmentEndpoint(stateRoot string) (runtimeidentity.PeerEndpoint, error) {
	store, err := runtimeidentity.Open(runtimeidentity.Config{StateRoot: stateRoot})
	if err != nil {
		return runtimeidentity.PeerEndpoint{}, err
	}
	return store.PeerEndpoint()
}

func productionBrowserTerminalIdentity(stateRoot, machineID string, generation uint64) (server.BrowserTerminalIdentity, error) {
	endpoint, err := runtimeEnvironmentEndpoint(stateRoot)
	if err != nil || endpoint.Generation != generation || len(endpoint.Certificate) == 0 {
		return server.BrowserTerminalIdentity{}, errors.Join(errEnvironmentEndpointPending, err)
	}
	rootFingerprint, err := endpointidentity.RootFingerprint(endpoint.RootPublicKey)
	if err != nil || endpoint.RootKeyID != "aek_"+rootFingerprint {
		return server.BrowserTerminalIdentity{}, errors.Join(ErrProductionInvalid, err)
	}
	certificate, err := endpointidentity.Verify(endpoint.Certificate, endpoint.RootPublicKey, endpointidentity.Expected{Role: endpointidentity.RoleMachine, EndpointID: machineID, Generation: generation}, serverclock.Now().UTC())
	if err != nil {
		return server.BrowserTerminalIdentity{}, errors.Join(ErrProductionInvalid, err)
	}
	now := serverclock.Now().UTC()
	lifetime := certificate.Claims.ExpiresAt.Sub(now)
	if lifetime > 24*time.Hour {
		lifetime = 24 * time.Hour
	}
	leaf, err := endpointidentity.NewTLSCertificate(certificate, endpoint.RootPublicKey, endpoint.QUICPrivateKey, now, lifetime)
	if err != nil {
		return server.BrowserTerminalIdentity{}, errors.Join(ErrProductionInvalid, err)
	}
	return server.BrowserTerminalIdentity{Certificate: append([]byte(nil), endpoint.Certificate...), RootKeyID: endpoint.RootKeyID, TLSCertificate: leaf}, nil
}

func waitEnvironmentBootstrap(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// productionEnvironmentKeySource is Windows' ENV host key store (the login user's credential store); Linux and
// macOS use the identity-wrapped portable store (productionEnvironmentKeySourceForState).
func productionEnvironmentKeySource(registration runtimeidentity.Registration) environmentkey.Source {
	return environmentkey.KeyringSource{Store: clientconfig.KeyringStore{}, MachineID: registration.MachineID, Generation: uint64(registration.InstallationGeneration), NotFound: func(err error) bool { return errors.Is(err, clientconfig.ErrSecretNotFound) }}
}

func waitForPeerEnrollment(ctx context.Context, enrollment peerEnrollmentEnsurer, interval time.Duration) error {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	reported := false
	failures := 0 // consecutive transient failures; they back off, a pending approval keeps the interval
	streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "peer_identity", Code: "peer_authority_failed"}
	for {
		err := enrollment.Ensure(ctx)
		if err == nil {
			streak.Succeed(ctx)
			return nil
		}
		wait := interval
		if !errors.Is(err, peeridentityenrollment.ErrPending) {
			if ctx.Err() != nil {
				return err
			}
			// Without a peer identity this machine has no peer networking: a transient failure is reported once per
			// streak, the last one when it ends the wait.
			streak.Fail(ctx, "peer_authority", err)
			if !transientNativePeerStart(err) {
				return err
			}
			failures = min(failures+1, 6)
			wait = backoff.Retry(failures+1, interval, time.Minute)
		} else if !reported {
			var pending *peeridentityenrollment.PendingError
			if errors.As(err, &pending) {
				slog.Warn("machine endpoint approval pending", "request_id", pending.RequestID, "safety_code", pending.SafetyCode, "expires_at", pending.ExpiresAt)
			}
			reported = true
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// newInspectorService creates the daemon's one shared inspector capture
// store, replay registry and loopback HTTP service. Captures stay in memory;
// a restart deletes them, but the capture switches the owner set survive it
// for every tunnel and for every temporary tunnel that resumes. Every operation re-verifies the caller's grant
// against live server authority over the host's machine identity; there is no
// local-owner substitution.
func newInspectorService(controlURL, stateRoot string, transport http.RoundTripper) (*inspectorapi.Service, *inspector.Store, *inspector.Registry, error) {
	source, err := machinecontrol.NewSource(machinecontrol.Config{ControlURL: controlURL, StateRoot: stateRoot, Transport: transport})
	if err != nil {
		return nil, nil, nil, err
	}
	authorize, err := inspectorauth.Config{BaseURL: controlURL, Source: source}.AuthorizeFunc()
	if err != nil {
		return nil, nil, nil, err
	}
	store := inspector.NewStore()
	// The setting of a tunnel deleted meanwhile goes with the first list of tunnels (runtimeattachment.EngineTunnels).
	if err := store.RestorePolicies(filepath.Join(stateRoot, "tunnel", "inspector-policies.json")); err != nil {
		return nil, nil, nil, err
	}
	registry := inspector.NewRegistry()
	service, err := inspectorapi.New(inspectorapi.Config{Store: store, Registry: registry, Authorize: authorize})
	if err != nil {
		return nil, nil, nil, err
	}
	return service, store, registry, nil
}

func writeLocalControlToken(stateRoot string) (string, error) {
	if !filepath.IsAbs(stateRoot) {
		return "", ErrProductionInvalid
	}
	value := make([]byte, 32)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(value)
	directory := filepath.Join(stateRoot, "runtime")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(directory, "local-control-token")
	if err := atomicfile.Write(path, []byte(token), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true}); err != nil {
		return "", err
	}
	return token, nil
}

func writeWorkerLocal(stateRoot, listenAddress string) error {
	body, err := json.Marshal(struct {
		Schema        string `json:"schema"`
		ListenAddress string `json:"listen_address"`
	}{"paperboat.worker-local/v1", listenAddress})
	if err != nil {
		return err
	}
	path := filepath.Join(stateRoot, "runtime", "worker-local.json")
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, Volatile: true})
}

func validatedMachineShellUnix(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		path = "/bin/sh"
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", errors.Join(ErrProductionInvalid, errors.New("machine shell must be an absolute canonical path"))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.Join(ErrProductionInvalid, errors.New("machine shell must resolve to an absolute canonical path"))
	}
	resolved := path
	if info.Mode()&os.ModeSymlink != 0 {
		resolved, err = filepath.EvalSymlinks(path)
	}
	if err != nil || !filepath.IsAbs(resolved) || filepath.Clean(resolved) != resolved {
		return "", errors.Join(ErrProductionInvalid, errors.New("machine shell must resolve to an absolute canonical path"))
	}
	info, err = os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", errors.Join(ErrProductionInvalid, errors.New("machine shell must be an executable regular file"))
	}
	return resolved, nil
}

func validateMachineWorkspaceUnix(root string) error {
	if strings.TrimSpace(root) == "" || !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return errors.Join(ErrProductionInvalid, errors.New("machine workspace must be an absolute canonical path"))
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.Join(ErrProductionInvalid, errors.New("machine workspace must be an existing non-symlink directory"))
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return errors.Join(ErrProductionInvalid, errors.New("machine workspace symlink resolution is not permitted"))
	}
	return nil
}

// jwksRefreshService re-reads the key set at half its lifetime (the server's max-age, one hour), so a
// rotation is known before the previous set ends; a failed read is retried after jwksRefreshRetry.
type jwksRefreshService struct {
	cache  *auth.JWKSCache
	cancel context.CancelFunc
	done   chan struct{}
}

const jwksRefreshRetry = time.Minute

func (s *jwksRefreshService) Start(context.Context) error {
	if s.cache == nil || s.cancel != nil {
		return ErrProductionInvalid
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go func() {
		defer safego.Report()
		defer close(s.done)
		timer := time.NewTimer(0)
		defer timer.Stop()
		// A failed read keeps the known keys until each one's expiry; a token signed by a key this machine does
		// not hold is refused (fail closed), so a rotation it cannot read stops admission until a read lands.
		streak := errorreport.Streak{Component: "paperboat-daemon", Operation: "authorization_keys", Code: "control_request_failed"}
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				attemptCtx, attemptCancel := context.WithTimeout(ctx, 10*time.Second)
				err := s.cache.Refresh(attemptCtx)
				attemptCancel()
				wait := s.cache.RefreshInterval()
				if err != nil {
					wait = min(wait, jwksRefreshRetry)
					if ctx.Err() == nil {
						streak.Fail(ctx, "control_request", err)
					}
				} else {
					streak.Succeed(ctx)
				}
				timer.Reset(wait)
			}
		}
	}()
	return nil
}

func (s *jwksRefreshService) Shutdown(ctx context.Context) error {
	if s.cancel == nil {
		return nil
	}
	s.cancel()
	select {
	case <-s.done:
		s.cancel, s.done = nil, nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func validatedControlURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Hostname() == "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, ErrProductionInvalid
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed, nil
}

// openControlAddresses loads the control and edge addresses kept in the runtime state root (shared/dnscap) and
// writes them back as they change. Only the runtime worker opens them: it dials the control plane and every edge.
func openControlAddresses(stateRoot string) {
	if filepath.IsAbs(stateRoot) {
		dnsfile.Open(filepath.Join(stateRoot, "runtime", "control-addresses.json"))
	}
}

func productionTransport(caPath string, environ func(string) string) (http.RoundTripper, error) {
	if environ == nil {
		return nil, ErrProductionInvalid
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS13}
	if caPath != "" {
		if !filepath.IsAbs(caPath) {
			return nil, ErrProductionInvalid
		}
		info, err := os.Lstat(caPath)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o022 != 0 || info.Size() < 1 || info.Size() > 1<<20 {
			return nil, ErrProductionInvalid
		}
		encoded, err := os.ReadFile(caPath)
		if err != nil {
			return nil, err
		}
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM(encoded) {
			return nil, ErrProductionInvalid
		}
		tlsConfig.RootCAs = roots
	}
	transportConfig := httptransport.DevelopmentConfig()
	transportConfig.UserAgent = "paperboat/" + buildinfo.Version
	transportConfig.TLSConfig = tlsConfig
	transportConfig.CacheDNS = true
	administrator := httptransport.ProxySnapshot{
		HTTPProxy:  strings.TrimSpace(environ("PAPERBOAT_HTTP_PROXY")),
		HTTPSProxy: strings.TrimSpace(environ("PAPERBOAT_HTTPS_PROXY")),
		NoProxy:    strings.TrimSpace(environ("PAPERBOAT_NO_PROXY")),
		Generation: 1,
	}
	if err := httptransport.ValidateProxySnapshot(administrator); err != nil {
		return nil, errors.Join(ErrProductionInvalid, err)
	}
	transportConfig.ProxySource = httptransport.PriorityProxySource{
		Administrator: httptransport.StaticProxySource{Value: administrator},
		Environment:   httptransport.EnvironmentProxySource{},
		System:        httptransport.NativeSystemProxySource{},
	}
	return httptransport.New(transportConfig)
}
func valueOrRuntime(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}

func safeProductionEnvironmentName(value string) bool {
	if value == "" {
		return false
	}
	for index, r := range value {
		if !(r >= 'A' && r <= 'Z' || r == '_' || index > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// workerServiceScope is the service the worker runs under: paperboatd as the machine service ("system"), or a
// user-mode paperboatd (a container run with --user), which sets usermode.Env for every child ("user").
func workerServiceScope() string {
	if usermode.Enabled() {
		return "user"
	}
	return "system"
}
