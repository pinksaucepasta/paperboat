//go:build darwin || linux || windows

package runtime

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	typedhealth "github.com/pinksaucepasta/paperboat/shared/health"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/bandwidth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcastserver"
	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/configapply"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/execprocess"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/filetransfer"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	stablehostd "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/inspectorapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/preview"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/process"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordingcontrol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recordings"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
	hosttelemetry "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/telemetry"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	"github.com/pinksaucepasta/paperboat/cli/internal/systemenv"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

var ErrHostInvalid = errors.New("invalid host runtime composition")

type HostConfig struct {
	Runtime            runtimeconfig.Config
	ListenAddress      string
	WorkspaceRoot      string
	ShellPath          string
	AgentEnvironment   []string
	OriginPatterns     []string
	EnvironmentID      string
	MachineID          string
	InboxPath          func() (string, error)
	AgentTokenFile     string
	ShutdownTimeout    time.Duration
	RecoveryExitSignal string
	FileTransferPolicy *filetransfer.PolicyStore
}

type HostDependencies struct {
	Sessions                  session.Service
	Executions                execprocess.Service
	ReuseAgentToken           bool
	Bandwidth                 *bandwidth.Recorder
	RecordTerminalJoin        server.TerminalJoinRecorder
	RecordExecEnd             server.ExecEndRecorder
	Authorizer                server.AuthorizerFactory
	BrowserTerminalAuthorizer server.AuthorizerFactory
	BrowserTerminalIdentity   server.BrowserTerminalIdentityProvider
	AuthorizationService      Service
	Listener                  ListenerFactory
	// NetworkMonitor watches the platform network and records its changes.
	NetworkMonitor       Service
	PreviewRoutesChanged func()
	PreviewDispatcher    server.PreviewDispatcher
	// CreateTunnel creates a tunnel with this machine's proof, for the web console (nil: not served).
	CreateTunnel              server.TunnelCreator
	PreviewRecovery           Service
	PreviewOwnerSessions      *preview.OwnerSessionLeaseManager
	RuntimeObservationService Service
	RuntimeAttachmentService  Service
	// EngineTunnels serves the machine's tunnels on its runtime carriers (PLAN 3a step 4).
	EngineTunnels          Service
	ManagedEnvironment     envinject.EnvironmentSource
	ConfigApply            configapply.Handler
	ConfigCompare          server.ConfigComparisonReader
	ConfigApplyProof       bool
	ConfigSync             Service
	Random                 io.Reader
	SessionLauncherFactory func(session.Service) (server.SessionLauncher, error)
	HealthTracker          *typedhealth.HealthTracker
	Metrics                *hosttelemetry.Registry
	EventLog               *sharedtelemetry.EventLog
	LocalControlToken      string
	// Inspector is the daemon-local inspector HTTP service (bounded
	// sanitized retrieval and deliberate audited replay). It is mounted at
	// /v1/inspector/ only with a control token, on the loopback service.
	Inspector         *inspectorapi.Service
	ManagedSSH        *managedssh.Host
	ManagedSSHService Service
	NativePeerFactory func(func(net.Conn) error, http.Handler) (Service, error)
	NativeDispatch    *server.NativeDispatchConfig
	NativeWorkerEpoch uint64
	Capabilities      server.CapabilityGate
	// RecordingControl builds the team recordings controller over the host's sessions.
	StoredFiles func(*filetransfer.Service) (Service, error)
	// FileTransfers is given the host's transfers once they exist.
	FileTransfers    func(*filetransfer.Service)
	RecordingControl func(session.Service, execprocess.Service) (*recordingcontrol.Controller, error)
}

func previewPrivateTCPAccessHandler(value any) http.Handler {
	provider, ok := value.(interface{ PrivateTCPAccess() http.Handler })
	if !ok {
		return nil
	}
	return provider.PrivateTCPAccess()
}

type Host struct {
	// nativePeer is the machine's peer connection when this worker holds it (nil with a dispatch carrier).
	nativePeer          interface{ Quiesce(context.Context) error }
	workerMu            sync.RWMutex
	runtime             *Runtime
	hostd               *stablehostd.Daemon
	workers             *stablehostd.WorkerController
	http                *HTTPService
	handler             http.Handler
	sessions            session.Service
	executions          execprocess.Service
	dispatcher          *server.Dispatcher
	transfers           *filetransfer.Service
	nativeDispatch      *server.NativeDispatchHandler
	managedSSHSelection interface{ Disable(context.Context) error }
	health              *runtimeHealthSource
	cleanupUnstarted    func() error
	updateGate          hostdproto.UpdateGateHandler
	terminals           interface{ DrainBrowserTerminals(context.Context) error }
	localProxy          interface{ StopAccepting(context.Context) error }
}

func (h *Host) UpdateGate() hostdproto.UpdateGateHandler {
	if h == nil {
		return nil
	}
	return h.updateGate
}

func NewHost(ctx context.Context, config HostConfig, dependencies HostDependencies) (_ *Host, resultErr error) {
	usageService := &hostBandwidthService{recorder: dependencies.Bandwidth}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, usageService.Shutdown(context.Background()))
		}
	}()
	if err := config.Runtime.Validate(); err != nil || !LoopbackAddress(config.ListenAddress) || !filepath.IsAbs(config.WorkspaceRoot) || config.MachineID == "" || dependencies.Authorizer == nil {
		return nil, errors.Join(ErrHostInvalid, err)
	}
	if (dependencies.BrowserTerminalAuthorizer != nil) != (dependencies.BrowserTerminalIdentity != nil) {
		return nil, ErrHostInvalid
	}
	if dependencies.SessionLauncherFactory == nil && config.ShellPath == "" {
		return nil, ErrHostInvalid
	}
	if config.ShutdownTimeout == 0 {
		config.ShutdownTimeout = 30 * time.Second
	}
	if config.ShutdownTimeout <= 0 {
		return nil, ErrHostInvalid
	}
	if config.AgentTokenFile == "" {
		config.AgentTokenFile = filepath.Join(config.Runtime.StateRoot, "agent", "token")
	}
	if config.FileTransferPolicy == nil {
		config.FileTransferPolicy = filetransfer.NewPolicyStore(filetransfer.DefaultPolicy)
	}
	if !filepath.IsAbs(config.AgentTokenFile) {
		return nil, ErrHostInvalid
	}
	config.AgentEnvironment = append(config.AgentEnvironment,
		"PAPERBOAT_FILE_TRANSFER_ENDPOINT=http://"+config.ListenAddress+"/v1/file-transfers",
		"PAPERBOAT_FILE_TRANSFER_STAGING_ENDPOINT=http://"+config.ListenAddress+"/v1/local-file-transfers",
		"PAPERBOAT_RUNTIME_AGENT_TOKEN_FILE="+config.AgentTokenFile,
		"PAPERBOAT_WORKSPACE_ROOT="+config.WorkspaceRoot,
	)
	invalidConfigApply := dependencies.ConfigApplyProof && dependencies.ConfigApply == nil
	if invalidConfigApply {
		return nil, errors.Join(ErrHostInvalid, errors.New("invalid config-apply dependencies"))
	}
	adapter, err := pty.NewShellAdapter(config.WorkspaceRoot)
	if err != nil {
		return nil, err
	}
	resources := config.Runtime.Resources
	if resources == (runtimeconfig.ResourceLimits{}) {
		resources = runtimeconfig.DefaultResources
	}
	random := dependencies.Random
	if random == nil {
		random = rand.Reader
	}
	random = &lockedReader{reader: random}
	var agentToken string
	if dependencies.ReuseAgentToken {
		agentToken, err = readPersistentAgentToken(config.AgentTokenFile)
	} else {
		agentToken, err = writeAgentToken(config.AgentTokenFile, random)
	}
	if err != nil {
		return nil, err
	}

	durable, err := store.Open(ctx, store.Config{Root: config.Runtime.StateRoot})
	if err != nil {
		return nil, err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, durable.Close())
		}
	}()
	sessions := dependencies.Sessions
	if sessions == nil {
		recorder, recordingsErr := recordings.Open(recordings.Config{Root: filepath.Join(config.Runtime.StateRoot, "recordings")})
		if recordingsErr != nil {
			return nil, recordingsErr
		}
		sessions, err = session.NewManager(session.ManagerConfig{
			Recordings: recorder,
			LaunchContext: func(launchCtx context.Context, command pty.Command) (session.PTYProcess, error) {
				command, environmentErr := commandWithManagedEnvironmentContext(launchCtx, command, dependencies.ManagedEnvironment)
				if environmentErr != nil {
					return nil, environmentErr
				}
				return adapter.Start(command)
			},
			Random: random, HistoryBytes: resources.HistoryBytes,
			AttachmentBytes: config.Runtime.Limits.PendingOutputBytes,
			MaxSessions:     resources.MaxSessions, MaxAttachments: resources.MaxAttachments,
			MaxInputDecisions:  resources.MaxInputDecisions,
			TerminationTimeout: 10 * time.Second, TerminationGrace: 2 * time.Second,
			Store:              durable,
			RecoveryExitSignal: config.RecoveryExitSignal,
		})
		if err != nil {
			return nil, err
		}
	}
	if dependencies.Sessions != nil && dependencies.ManagedEnvironment != nil {
		sessions = launchSessions{Service: sessions, source: dependencies.ManagedEnvironment}
	}
	var browserOutput *browserbroadcastserver.Registry
	if (dependencies.BrowserTerminalAuthorizer != nil) && dependencies.BrowserTerminalIdentity != nil {
		browserOutput, err = browserbroadcastserver.NewRegistry(sessions, func(ctx context.Context) (ed25519.PrivateKey, error) {
			identity, identityErr := dependencies.BrowserTerminalIdentity(ctx)
			if identityErr != nil {
				return nil, identityErr
			}
			private, ok := identity.TLSCertificate.PrivateKey.(ed25519.PrivateKey)
			if !ok {
				return nil, server.ErrBrowserTerminalIdentityUnavailable
			}
			return private, nil
		})
		if err != nil {
			return nil, err
		}
		if attachment, ok := dependencies.RuntimeAttachmentService.(*runtimeattachment.Service); ok {
			if err := attachment.BindBroadcaster(browserOutput); err != nil {
				return nil, err
			}
		}
	}
	var sessionLauncher server.SessionLauncher
	if dependencies.SessionLauncherFactory != nil {
		sessionLauncher, err = dependencies.SessionLauncherFactory(sessions)
	} else {
		sessionLauncher, err = process.NewShellLauncher(config.ShellPath, config.AgentEnvironment, sessions)
	}
	if err != nil || sessionLauncher == nil {
		return nil, errors.Join(ErrHostInvalid, err)
	}
	journal, err := operation.NewPersistentJournal(ctx, resources.MaxConcurrentOps*32, durable, time.Hour, nil)
	if err != nil {
		return nil, err
	}

	healthSource := &runtimeHealthSource{}
	recipient := func(sessionID, machineID string) (string, error) {
		writers, err := sessions.ActiveWriters(sessionID)
		if err != nil {
			return "", err
		}
		return filetransfer.WriterRecipient(writers, machineID)
	}
	executionConfig := execprocess.Config{
		WorkspaceRoot: config.WorkspaceRoot, BaseEnvironment: executionEnvironment(config.AgentEnvironment),
		MaximumActive: resources.MaxConcurrentOps, MaximumOperations: resources.MaxConcurrentOps * 32,
		ReplayBytes: int(config.Runtime.Limits.PendingOutputBytes), CancelGrace: 2 * time.Second, Store: durable,
	}
	if dependencies.ManagedEnvironment != nil {
		// Resolve at process creation so updates affect only new executions and
		// secret values never enter the durable operation journal.
		executionConfig.ManagedEnvironment = managedEnvironmentForLaunch(dependencies.ManagedEnvironment)
	}
	executions := dependencies.Executions
	if executions == nil {
		executions, err = execprocess.NewPersistent(ctx, executionConfig)
	}
	if err != nil {
		return nil, err
	}
	if dependencies.Executions != nil && dependencies.ManagedEnvironment != nil {
		executions = launchExecutions{Service: executions, source: dependencies.ManagedEnvironment}
	}
	transferService, err := filetransfer.New(filetransfer.Config{
		Root: filepath.Join(config.Runtime.StateRoot, "file-transfers"), LocalMachineID: config.MachineID, Store: durable,
		PublishRoot: config.InboxPath, EnsurePublishRoot: inbox.EnsurePath, Random: random, Policy: config.FileTransferPolicy,
	})
	if err != nil {
		return nil, err
	}
	if dependencies.FileTransfers != nil {
		dependencies.FileTransfers(transferService)
	}
	var storedControl Service
	if dependencies.StoredFiles != nil {
		storedControl, err = dependencies.StoredFiles(transferService)
		if err != nil {
			return nil, err
		}
	}
	var openFileLists func(context.Context, []terminaldetails.SealedList) ([]terminaldetails.FileList, error)
	if stored, ok := storedControl.(*storedFileControl); ok {
		openFileLists = stored.openFileLists
	}
	var recordingControl *recordingcontrol.Controller
	var recordingDecisions server.RecordingControl
	if dependencies.RecordingControl != nil {
		if recordingControl, err = dependencies.RecordingControl(sessions, executions); err != nil {
			return nil, err
		}
		recordingDecisions = recordingControl
	}
	dispatcher, err := server.NewDispatcher(server.DispatcherConfig{
		Recordings:         recordingDecisions,
		Diagnostics:        diagnostics.FromContext(ctx),
		RecordTerminalJoin: dependencies.RecordTerminalJoin,
		RecordExecEnd:      dependencies.RecordExecEnd,
		BrowserOutput:      browserOutput,
		Sessions:           sessions, Health: healthSource, SessionLauncher: sessionLauncher,
		WorkspaceRoot: config.WorkspaceRoot, Random: random,
		ConfigApply:   dependencies.ConfigApply,
		ConfigCompare: dependencies.ConfigCompare,
		FileTransfers: transferService, Exec: executions,
		SSH: dependencies.ManagedSSH, Capabilities: dependencies.Capabilities,
		Inspector: browserInspector(dependencies.Inspector),
		InboxPath: config.InboxPath, SendInboxFile: sendInboxFile, Grants: dependencies.Authorizer, OpenFileLists: openFileLists,
	})
	if err != nil {
		return nil, err
	}
	transferHandlerConfig := server.FileTransferHandlerConfig{
		Service: transferService, Journal: journal, Authorizer: dependencies.Authorizer,
		AuthorizeCreate: func(authorization server.Authorization, request server.CreateFileTransferRequest) bool {
			return (dependencies.Capabilities == nil || dependencies.Capabilities.Enabled("file-transfer.v1")) && transferCreateAllowed(config.MachineID, authorization, request)
		},
		ResolveDeliveryClient: func(authorization server.Authorization, request server.CreateFileTransferRequest) (string, error) {
			return deliveryClient(config.MachineID, authorization, request, recipient)
		},
	}
	transferHandler, err := server.NewNativeFileTransferHandler(transferHandlerConfig)
	if err != nil {
		return nil, err
	}
	// The Inbox is read only over end-to-end encrypted streams: a native file stream (the app) and the console's machine
	// channel (the dispatcher). The control plane's route through the edge only has a file held or sized.
	var nativeTransferHandler http.Handler = transferHandler
	var inboxHandler http.Handler
	if config.InboxPath != nil {
		inboxConfig := server.InboxHandlerConfig{Authorizer: dependencies.Authorizer, MachineID: config.MachineID, InboxPath: config.InboxPath, Transfers: transferService, Capabilities: dependencies.Capabilities}
		if inboxHandler, err = server.NewInboxHandler(inboxConfig); err != nil {
			return nil, err
		}
		inboxConfig.Native = true
		nativeInboxHandler, err := server.NewInboxHandler(inboxConfig)
		if err != nil {
			return nil, err
		}
		nativeTransferHandler = server.NativeFilesHandler(transferHandler, nativeInboxHandler)
	}
	providers := []protocol.CapabilityProvider{dispatcher}
	available, err := protocol.AvailableCapabilities(providers...)
	if err != nil {
		return nil, err
	}
	var protocolMetrics server.MetricRecorder
	if dependencies.Metrics != nil {
		protocolMetrics = dependencies.Metrics
	}
	// EternalTerminal's 5 s keepalive (~/ref/EternalTerminal/src/base/Headers.hpp:225); mosh acks every 3 s
	// (~/ref/mosh/src/network/transportsender.h:51). Peer-to-peer only; the clients' stall bound follows it.
	const terminalHeartbeatInterval = 5 * time.Second
	protocolServer, err := server.New(server.Config{
		Negotiator: protocol.Negotiator{Available: available, ConfigApplyProof: dependencies.ConfigApplyProof},
		Journal:    journal, Authorizer: nil, Handler: dispatcher,
		MaxConcurrent:     resources.MaxConcurrentOps,
		HeartbeatInterval: terminalHeartbeatInterval,
		MutationDeadline:  config.Runtime.Limits.MutationDeadline,
		Metrics:           protocolMetrics,
	})
	if err != nil {
		return nil, err
	}
	connectionLimiter, err := server.NewConnectionLimiter(resources.MaxAttachments * resources.MaxSessions)
	if err != nil {
		return nil, err
	}
	nativeManager, err := server.NewNativeAssociationManager(server.NativeAssociationConfig{
		Server: protocolServer, Authorizer: dependencies.Authorizer, Limiter: connectionLimiter, Random: random,
	})
	if err != nil {
		return nil, err
	}
	var nativePeerService Service
	if dependencies.NativePeerFactory != nil {
		nativePeerService, err = dependencies.NativePeerFactory(nativeManager.Serve, nativeTransferHandler)
		if err != nil || nativePeerService == nil {
			return nil, errors.Join(ErrHostInvalid, err)
		}
	}
	websocketHandler, err := server.NewWebSocketHandler(server.WebSocketHandlerConfig{
		Server: protocolServer, Authorizer: server.ControlPlaneAuthorizer(dependencies.Authorizer),
		OriginPatterns: append([]string(nil), config.OriginPatterns...),
		MaxConnections: resources.MaxAttachments * resources.MaxSessions,
		Limiter:        connectionLimiter,
	})
	if err != nil {
		return nil, err
	}
	var browserTerminalHandler http.Handler
	if dependencies.BrowserTerminalAuthorizer != nil {
		var browserTerminals *server.BrowserTerminalWebSocketHandler
		browserTerminals, err = server.NewBrowserTerminalWebSocketHandler(server.BrowserTerminalWebSocketHandlerConfig{
			Server: protocolServer, Authorizer: dependencies.BrowserTerminalAuthorizer, Bandwidth: dependencies.Bandwidth,
			Identity:       dependencies.BrowserTerminalIdentity,
			OriginPatterns: append([]string(nil), config.OriginPatterns...),
			MaxConnections: resources.MaxAttachments * resources.MaxSessions,
			Limiter:        connectionLimiter,
			Diagnostics:    diagnostics.FromContext(ctx),
		})
		if err != nil {
			return nil, err
		}
		browserTerminalHandler = browserTerminals
		if attachment, ok := dependencies.RuntimeAttachmentService.(*runtimeattachment.Service); ok {
			attachment.OnTerminalHandover(func() { browserTerminals.CloseAll(1001, "moved") })
		}
	}
	mux := http.NewServeMux()
	var nativeDispatch *server.NativeDispatchHandler
	if dependencies.NativeDispatch != nil {
		dispatchConfig := *dependencies.NativeDispatch
		if dispatchConfig.MaximumConcurrent == 0 {
			dispatchConfig.MaximumConcurrent = resources.MaxAttachments * resources.MaxSessions
		}
		if dispatchConfig.Authorize == nil {
			dispatchConfig.Authorize = nativeNetworkAuthorizer(dependencies.Authorizer)
		}
		dispatchAuthorize := dispatchConfig.Authorize
		dispatchConfig.Authorize = func(ctx context.Context, header streamauth.Header) (string, error) {
			capability := peerconsumer.ProtocolCapability(header.Consumer)
			if capability == "" || (dependencies.Capabilities != nil && !dependencies.Capabilities.Enabled(capability)) {
				return "", server.ErrStreamAuthorization
			}
			return dispatchAuthorize(ctx, header)
		}
		dispatchConfig.AuthorizeResume = func(_ context.Context, header streamauth.Header) (string, error) {
			if dependencies.Capabilities != nil && !dependencies.Capabilities.Enabled("terminal.v1") {
				return "", server.ErrStreamAuthorization
			}
			return header.Resume, nil
		}
		// An offline terminal or exec session was admitted by the carrier from its signed scopes (F21-11); the worker
		// only checks that the capability is enabled here, and the native manager then authorizes the one session from
		// the admitted peer (server.offlineAuthorizer).
		dispatchConfig.AuthorizeOffline = func(_ context.Context, header streamauth.Header) (string, error) {
			capability := map[string]string{"terminal": "terminal.v1", "exec": "exec.v1"}[header.Consumer]
			if capability == "" || dependencies.Capabilities != nil && !dependencies.Capabilities.Enabled(capability) {
				return "", server.ErrStreamAuthorization
			}
			return header.OperationID, nil
		}
		if dispatchConfig.SSHTarget == nil && dependencies.ManagedSSH != nil {
			dispatchConfig.SSHTarget = func(context.Context) (managedssh.HostTarget, error) {
				target, ok := dependencies.ManagedSSH.Target()
				if !ok {
					return target, managedssh.ErrSSHHostStale
				}
				return target, nil
			}
		}
		if dispatchConfig.SSHTarget != nil {
			sshTarget := dispatchConfig.SSHTarget
			dispatchConfig.SSHTarget = func(ctx context.Context) (managedssh.HostTarget, error) {
				if dependencies.Capabilities != nil && !dependencies.Capabilities.Enabled("ssh.v1") {
					return managedssh.HostTarget{}, server.ErrStreamAuthorization
				}
				return sshTarget(ctx)
			}
		}
		dispatchConfig.ServeStream = func(streamCtx context.Context, header streamauth.Header, conn net.Conn) error {
			switch header.Consumer {
			case "terminal", "exec", "config_compare", "recording", peerconsumer.TerminalDetails:
				return nativeManager.Serve(conn)
			case "file_transfer":
				return server.ServeHTTPConnection(streamCtx, conn, nativeTransferHandler)
			case "inspector":
				if dependencies.Inspector == nil {
					return ErrHostInvalid
				}
				return (&productionNativePeerService{config: productionNativePeerConfig{inspector: http.HandlerFunc(dependencies.Inspector.ServeAuthenticatedHTTP)}}).serveInspector(streamCtx, header, conn)
			case "private_tcp":
				if dispatchConfig.Current == nil || dispatchConfig.DialPrivate == nil {
					return server.ErrNativePrivateBinding
				}
				return server.ServeNativePrivateTCP(streamCtx, header, conn, dispatchConfig.Current, bindingTCPDial(header, dispatchConfig.DialPrivate))
			case "private_udp":
				return server.ServeNativePrivateUDP(streamCtx, header, conn, nil, dispatchConfig.Current, dispatchConfig.OpenPrivateUDP, nil)
			default:
				return ErrHostInvalid
			}
		}
		nativeDispatch, err = server.NewNativeDispatchHandler(dispatchConfig)
		if err != nil {
			return nil, err
		}
		mux.Handle(server.NativeDispatchPath, nativeDispatch)
	}

	if dependencies.PreviewOwnerSessions != nil && dependencies.LocalControlToken != "" {
		mux.Handle("/v1/preview-owner-sessions", dependencies.PreviewOwnerSessions)
		mux.Handle("/v1/preview-owner-sessions/", dependencies.PreviewOwnerSessions)
	}
	if source, ok := dependencies.ManagedEnvironment.(ownerShellEnvironment); ok {
		if handler := newShellEnvironmentHandler(source, dependencies.LocalControlToken); handler != nil {
			mux.Handle(ShellEnvironmentPath, handler)
			mux.Handle(ShellEnvironmentLaunchPath, handler)
			mux.Handle(ShellEnvironmentNamesPath, handler)
		}
	}
	if dependencies.Inspector != nil && dependencies.LocalControlToken != "" {
		mux.Handle("/v1/inspector/", dependencies.Inspector)
	}
	if handler := previewPrivateTCPAccessHandler(dependencies.PreviewDispatcher); handler != nil {
		mux.Handle("/v1/private-tcp-access", handler)
		mux.Handle("/v1/private-tcp-access/", handler)
	}
	mux.Handle("/v1/runtime", websocketHandler)
	if browserTerminalHandler != nil {
		mux.Handle("/v1/browser-terminal", browserTerminalHandler)
	}
	eligibleDestinations := func(sessionID string) ([]string, error) {
		writers, err := sessions.ActiveWriters(sessionID)
		if err != nil {
			return nil, err
		}
		return filetransfer.EligibleWriterMachines(writers), nil
	}
	localTransferHandler, localTransferErr := server.NewNativeLocalFileTransferHandler(server.LocalFileTransferConfig{Token: agentToken, MachineID: config.MachineID, Service: transferService, ResolveRecipient: recipient, EligibleDestinations: eligibleDestinations})
	if localTransferErr != nil {
		return nil, localTransferErr
	}
	mux.Handle("/v1/local-file-transfers", localTransferHandler)
	mux.Handle("/v1/local-file-transfers/", localTransferHandler)
	if dependencies.PreviewDispatcher != nil {
		previewDispatchHandler, dispatchErr := server.NewPreviewDispatchHandler(server.PreviewDispatchHandlerConfig{Authorizer: dependencies.Authorizer, Dispatcher: dependencies.PreviewDispatcher, MachineID: config.MachineID, Capabilities: dependencies.Capabilities})
		if dispatchErr != nil {
			return nil, dispatchErr
		}
		mux.Handle("/v1/preview-launches", adoptSupportReference(previewDispatchHandler))
	}
	if dependencies.CreateTunnel != nil {
		tunnelCreateHandler, createErr := server.NewTunnelCreateHandler(server.TunnelCreateHandlerConfig{Authorizer: dependencies.Authorizer, MachineID: config.MachineID, Create: dependencies.CreateTunnel})
		if createErr != nil {
			return nil, createErr
		}
		mux.Handle("/v1/tunnel-creates", adoptSupportReference(tunnelCreateHandler))
	}
	if inboxHandler != nil {
		mux.Handle("/v1/inbox-files/", inboxHandler)
	}
	registerHostLivenessAndDiagnostics(mux, healthSource, dependencies.HealthTracker, dependencies.Metrics, dependencies.EventLog, func() HostWorkloadCounts {
		return hostWorkloadCounts(sessions, transferService)
	})
	if dependencies.Metrics != nil {
		mux.Handle("/metrics", dependencies.Metrics.Handler())
	}
	httpService, err := NewHTTPService(HTTPConfig{Address: config.ListenAddress, Handler: mux, Listener: dependencies.Listener, NativeHandler: func(conn net.Conn) { _ = nativeManager.Serve(conn) }})
	if err != nil {
		return nil, err
	}
	// The stable daemon owns every component which terminates or routes a live
	// workload. A replaceable worker only coordinates policy and the control
	// plane. This is the update boundary: stopping a worker must never call
	// ShutdownForRecovery or close a connection accepted by hostd.
	stableComponents := make([]stablehostd.Component, 0, 13)

	if dependencies.Bandwidth != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "bandwidth", Required: true, Service: usageService})
	}
	transferCleanup := &filetransfer.CleanupWorker{Service: transferService}
	stableComponents = append(stableComponents,
		stablehostd.Component{Name: "storage", Required: true, Service: shutdownService{shutdown: func(context.Context) error { return durable.Close() }}},
		stablehostd.Component{Name: "sessions", Required: true, Service: shutdownService{shutdown: sessions.Shutdown}},
		stablehostd.Component{Name: "file_transfer_cleanup", Required: true, Service: transferCleanup},
	)
	if dependencies.Inspector != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "inspector_retention", Required: true, Service: dependencies.Inspector})
	}
	workerComponents := []Component{{Capability: "worker_lifecycle", Required: true, Service: workerLifecycleService{}}}
	if dependencies.AuthorizationService != nil {
		// Authorization refresh and ENV recipient registration belong to the
		// stable host, including packaged startup without an in-process worker.
		stableComponents = append(stableComponents, stablehostd.Component{Name: "authorization", Required: false, Service: dependencies.AuthorizationService})
	}
	if dependencies.ConfigSync != nil {
		if stableHostOwnsCoordination() {
			stableComponents = append(stableComponents, stablehostd.Component{Name: "config_sync", Required: true, Service: dependencies.ConfigSync})
		} else {
			workerComponents = append(workerComponents, Component{Capability: "config_sync", Required: true, Service: dependencies.ConfigSync})
		}
	}
	stableComponents = append(stableComponents, stablehostd.Component{Name: "protocol", Required: true, Service: protocolServer})
	if nativePeerService != nil {
		// Restartable after a failed Start (native_peer_unix.go Start resets its state), so it is retried.
		stableComponents = append(stableComponents, stablehostd.Component{Name: "peer_transport", Required: false, Retry: true, Service: nativePeerService})
	}
	if dependencies.NetworkMonitor != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "network_monitor", Required: true, Service: dependencies.NetworkMonitor})
	}
	if nativeDispatch != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "native_dispatch", Required: true, Service: shutdownService{shutdown: nativeDispatch.Close}})
	}
	stableComponents = append(stableComponents, stablehostd.Component{Name: "control_plane", Required: true, Service: httpService})
	if dependencies.RuntimeAttachmentService != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "runtime_attachment", Required: false, Service: dependencies.RuntimeAttachmentService})
	}
	if dependencies.EngineTunnels != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "engine_tunnels", Required: false, Service: dependencies.EngineTunnels})
	}
	if dependencies.ManagedSSHService != nil {
		// Managed SSH is an independently selectable incoming capability. An
		// unavailable target authority must fail SSH closed without taking the
		// terminal, file-transfer, or preview services down with it. Its Start only launches its loop, so it
		// is local: behind the Remote ones it would publish host keys and report ssh.v1 late after a restart.
		stableComponents = append(stableComponents, stablehostd.Component{Name: "managed_ssh_authority", Required: false, Service: dependencies.ManagedSSHService})
	}
	// Components that ask the control plane while they start are Remote: their Start waits out request timeouts when
	// Paperboat is unreachable (35 s after a restart in an outage), so they start after hostd's Start returned and the
	// host serves exec, terminals and files from its cached state, and reports ready, meanwhile (offline until revoked).
	if dependencies.PreviewRecovery != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "preview_recovery", Required: false, Retry: true, Remote: true, Service: dependencies.PreviewRecovery})
	}
	if dependencies.RuntimeObservationService != nil {
		// Presence is a stable host responsibility. The replaceable worker
		// negotiates lifecycle only and is not guaranteed to run on every
		// platform, so placing this service in workerComponents silently stops
		// heartbeats after an update (and on hostd-only startup). Keep the
		// observation loop alive with the same daemon that owns the machine
		// identity and local control plane.
		stableComponents = append(stableComponents, stablehostd.Component{Name: "runtime_observation", Required: false, Remote: true, Service: dependencies.RuntimeObservationService})
	}
	if storedControl != nil {
		stableComponents = append(stableComponents, stablehostd.Component{Name: "stored_files", Required: false, Service: storedControl})
	}
	if recordingControl != nil {
		// Recording is optional: a policy Paperboat cannot serve must not take terminals down.
		stableComponents = append(stableComponents, stablehostd.Component{Name: "recording_control", Required: false, Service: recordingControl})
	}
	var hostRuntime *Runtime // set below, before the daemon starts
	daemon, err := stablehostd.New(stablehostd.Config{
		Workloads:  stablehostd.Workloads{Sessions: sessions, Executions: executions, Transfers: transferService, ManagedSSH: dependencies.ManagedSSH},
		Components: stableComponents, ShutdownTimeout: config.ShutdownTimeout,
		Report: func(component string, err error, retryAfter time.Duration) {
			hostRuntime.ReportComponentStep(component, err, retryAfter)
		},
	})
	if err != nil {
		return nil, errors.Join(ErrHostInvalid, err)
	}
	runtime, err := NewRuntime(Config{
		Version: config.Runtime.Version, Components: workerComponents, ShutdownTimeout: config.ShutdownTimeout,
		HealthTracker: dependencies.HealthTracker, Metrics: dependencies.Metrics, EventLog: dependencies.EventLog,
	})
	if err != nil {
		return nil, err
	}
	hostRuntime = runtime
	workers, err := stablehostd.NewWorkerController(daemon)
	if err != nil {
		return nil, errors.Join(ErrHostInvalid, err)
	}
	healthSource.set(runtime, workerComponents)
	if provider, ok := dependencies.ManagedSSHService.(capabilityHealthProvider); ok {
		healthSource.dynamic["ssh.v1"] = provider
	}
	host := &Host{runtime: runtime, hostd: daemon, workers: workers, http: httpService, handler: mux, sessions: sessions, executions: executions, dispatcher: dispatcher, transfers: transferService, nativeDispatch: nativeDispatch, health: healthSource, cleanupUnstarted: func() error {
		var dispatchErr error
		if nativeDispatch != nil {
			dispatchErr = nativeDispatch.Close(context.Background())
		}
		return errors.Join(dispatchErr, durable.Close(), usageService.Shutdown(context.Background()))
	}}
	if quiescer, ok := nativePeerService.(interface{ Quiesce(context.Context) error }); ok {
		host.nativePeer = quiescer
	}
	host.managedSSHSelection, _ = dependencies.ManagedSSHService.(interface{ Disable(context.Context) error })
	host.terminals, _ = dependencies.RuntimeAttachmentService.(interface{ DrainBrowserTerminals(context.Context) error })
	host.localProxy, _ = dependencies.PreviewRecovery.(interface{ StopAccepting(context.Context) error })
	host.updateGate, err = newStandaloneUpdateGate(standaloneUpdateGateConfig{MachineID: config.MachineID, StatePath: filepath.Join(config.Runtime.StateRoot, "updates", "standalone-deployment-gate.json"), Health: mux, BeginUpdate: host.beginTransferUpdate, EndUpdate: host.endTransferUpdate})
	if err != nil {
		return nil, errors.Join(ErrHostInvalid, err)
	}
	return host, nil
}

func commandWithManagedEnvironmentContext(ctx context.Context, command pty.Command, managed envinject.EnvironmentSource) (pty.Command, error) {
	if managed == nil {
		return command, nil
	}
	values, err := managedEnvironmentForLaunch(managed)(ctx)
	if err != nil {
		return pty.Command{}, err
	}
	command.Env, err = envinject.Merge(command.Env, values)
	if err != nil {
		return pty.Command{}, err
	}
	return command, nil
}

func managedEnvironmentForLaunch(source envinject.EnvironmentSource) func(context.Context) ([]string, error) {
	if source == nil {
		return nil
	}
	return func(ctx context.Context) ([]string, error) {
		if ctx == nil {
			return nil, ErrProductionInvalid
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var values []string
		var err error
		if contextual, ok := source.(interface {
			EnvironmentForLaunch(context.Context) ([]string, error)
		}); ok {
			values, err = contextual.EnvironmentForLaunch(ctx)
		} else {
			values, err = source.Environment()
		}
		// Managed ENV is an addition to a launch, never a precondition: when it
		// cannot be delivered the process runs without those values and the
		// caller is told once through the launch notices.
		if err != nil && ctx.Err() == nil && envinject.Undeliverable(err) {
			envinject.NoteLaunch(ctx, envinject.LaunchNoticeFor(err))
			return machineRecipeEnvironment(nil), nil
		}
		if err != nil {
			return values, err
		}
		return machineRecipeEnvironment(values), nil
	}
}

// machineRecipeValues are a recipe machine's vault values (the machine-wide record); empty elsewhere.
var machineRecipeValues = func() []string { return systemenv.Host(goruntime.GOOS).Values() }

// machineRecipeEnvironment adds the recipe's values to a pb exec/ssh launch under names the workspace
// ENV does not set, whatever the shell's startup files do.
func machineRecipeEnvironment(values []string) []string {
	return systemenv.AddMissing(values, machineRecipeValues())
}

// OpenSSHStreams is the number of managed SSH connections this host bridges itself.
func (h *Host) OpenSSHStreams() int {
	if h == nil || h.hostd == nil {
		return 0
	}
	return h.hostd.Workloads().ManagedSSH.OpenStreams()
}

// activeTransfers is the number of file transfers this host serves now.
func (h *Host) activeTransfers() int {
	if h == nil || h.transfers == nil {
		return 0
	}
	return int(h.transfers.ActiveCount())
}

// WorkloadStatus counts the ownership-bearing workloads (executions and transfers, not merely network clients)
// that fence a supervisor maintenance activation.
func (h *Host) WorkloadStatus() hostdproto.WorkloadStatus {
	if h == nil {
		return hostdproto.WorkloadStatus{}
	}
	var protected uint64
	if h.executions != nil {
		protected += uint64(len(h.executions.ActiveSnapshots()))
	}
	if h.transfers != nil {
		protected += h.transfers.ActiveCount()
	}
	return hostdproto.WorkloadStatus{Protected: protected}
}

func (h *Host) beginTransferUpdate(ctx context.Context, transactionID string) error {
	if h == nil || h.transfers == nil {
		return ErrHostInvalid
	}
	return h.transfers.BeginUpdate(ctx, transactionID)
}

func (h *Host) endTransferUpdate(transactionID string) error {
	if h == nil || h.transfers == nil {
		return ErrHostInvalid
	}
	return h.transfers.EndUpdate(transactionID)
}

func writeAgentToken(path string, random io.Reader) (string, error) {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(directory)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", ErrHostInvalid
	}
	if err := os.Chmod(directory, 0o700); err != nil {
		return "", err
	}
	if info, err = os.Lstat(path); err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return "", ErrHostInvalid
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := io.ReadFull(random, raw); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	if err := atomicfile.Write(path, []byte(token+"\n"), atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1}); err != nil {
		return "", err
	}
	return token, nil
}

func (h *Host) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.workerMu.RLock()
	worker := h.runtime
	h.workerMu.RUnlock()
	if h.hostd == nil || h.workers == nil {
		return worker.Start(ctx)
	}
	if err := h.hostd.Start(ctx); err != nil {
		return err
	}
	if err := h.workers.Start(ctx, worker); err != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return errors.Join(err, h.hostd.Shutdown(shutdownCtx))
	}
	return nil
}

// StartHostd starts only the stable daemon. The hostd process uses this entry
// point before it launches the separately fenced runtime worker. Starting the
// in-process Runtime here would create a second lifecycle owner and can stop
// stable services when the external worker is activated or replaced.
func (h *Host) StartHostd(ctx context.Context) error {
	if h == nil || h.hostd == nil {
		return ErrHostInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return h.hostd.Start(ctx)
}

// StartStable starts hostd-owned workloads and the coordination services whose
// health is exposed by the stable control plane. The separately fenced worker
// proves the selected runtime artifact and owns its lifecycle lease; it must
// not leave the actual authorization and observation services in New state.
func (h *Host) StartStable(ctx context.Context) error {
	return h.Start(ctx)
}

// ReplaceWorker swaps coordination only. Hostd-owned workload managers,
// accepted ingress, PTYs and streams continue running throughout the change.
func (h *Host) ReplaceWorker(ctx context.Context, candidate *Runtime) error {
	if h.workers == nil {
		return ErrHostInvalid
	}
	if candidate == nil {
		return ErrHostInvalid
	}
	replaceErr := h.workers.Replace(ctx, candidate)
	if replaceErr != nil {
		var committed *stablehostd.ReplacementCommittedError
		if !errors.As(replaceErr, &committed) {
			return replaceErr
		}
	}
	h.workerMu.Lock()
	h.runtime = candidate
	h.workerMu.Unlock()
	if h.health != nil {
		h.health.set(candidate, candidate.config.Components)
	}
	return replaceErr
}

func (h *Host) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	h.workerMu.RLock()
	worker := h.runtime
	h.workerMu.RUnlock()
	if worker != nil && worker.State() == New && h.cleanupUnstarted != nil && (h.hostd == nil || !h.hostd.Running()) {
		cleanup := h.cleanupUnstarted
		h.cleanupUnstarted = nil
		return cleanup()
	}
	// New local connections go to the next generation, which shares the listener, before any slow drain
	// (Tailscale ipnserver closes its listener first at shutdown).
	h.http.StopAccepting()
	if h.hostd == nil || h.workers == nil {
		return worker.Shutdown(ctx)
	}
	return errors.Join(h.workers.Shutdown(ctx), h.hostd.Shutdown(ctx))
}

// StopAccepting closes the loopback listener and keeps the accepted connections; ResumeAccepting binds it again.
// A Windows hostd handover moves the address to the next generation's worker this way (it cannot pass sockets).
func (h *Host) StopAccepting() { h.http.StopAccepting() }

func (h *Host) ResumeAccepting(ctx context.Context) error { return h.http.ResumeAccepting(ctx) }

// DeferControlPlaneBind makes Start leave the loopback address alone until BindControlPlane (before Start).
func (h *Host) DeferControlPlaneBind() { h.http.DeferBind() }

// BindControlPlane takes the loopback address after a deferred Start.
func (h *Host) BindControlPlane(ctx context.Context) error { return h.http.Bind(ctx) }

// DrainLocal stops accepting on the loopback listener and waits, until ctx
// ends, for in-flight local requests and, each up to runtimewire.DrainLimit,
// the file transfers its native streams carry and the browser terminals and
// open streams (previews) its runtime carriers hold. A retiring worker generation calls it before
// Shutdown while the next generation already serves the same socket.
func (h *Host) DrainLocal(ctx context.Context) error {
	var proxyErr error
	if h.localProxy != nil { // the next generation takes the browser proxy's port and system setting over
		proxyErr = h.localProxy.StopAccepting(ctx)
	}
	transfers, terminals := make(chan error, 1), make(chan error, 1)
	go func() {
		if h.nativeDispatch == nil {
			transfers <- nil
			return
		}
		drainCtx, cancel := context.WithTimeout(ctx, runtimewire.DrainLimit)
		defer cancel()
		transfers <- h.nativeDispatch.DrainTransfers(drainCtx)
	}()
	go func() {
		if h.terminals == nil {
			terminals <- nil
			return
		}
		terminals <- h.terminals.DrainBrowserTerminals(ctx)
	}()
	// Managed SSH bridges live in this worker: exiting would cut a user's SSH session (L15), and an update must never
	// cancel one (managedssh.Host.Disable). Wait for them like for transfers, bounded by ctx.
	ssh := make(chan error, 1)
	go func() { ssh <- waitNoneOpen(ctx, h.OpenSSHStreams) }()
	err := errors.Join(proxyErr, h.http.Shutdown(ctx), <-transfers, <-terminals, <-ssh)
	// New streams reach this worker through its peer connection until it exits: refuse them only once none is open,
	// and finish those admitted until then, so the exit cuts none (L15).
	if h.nativePeer != nil {
		err = errors.Join(err, h.nativePeer.Quiesce(ctx))
	}
	return err
}

// waitNoneOpen returns once open reports nothing open, or ctx's error when it ends first.
func waitNoneOpen(ctx context.Context, open func() int) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for open() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
	return nil
}

// ShutdownHostd drains the stable daemon after the external runtime worker has
// stopped. It deliberately does not touch the in-process Runtime, which was
// never started by StartHostd.
func (h *Host) ShutdownHostd(ctx context.Context) error {
	if h == nil || h.hostd == nil {
		return ErrHostInvalid
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return h.hostd.Shutdown(ctx)
}

// ShutdownStable is used by the stable hostd process after its external worker
// has been stopped. It drains coordination before durable hostd workloads.
func (h *Host) ShutdownStable(ctx context.Context) error {
	return h.Shutdown(ctx)
}
func (h *Host) State() State {
	h.workerMu.RLock()
	defer h.workerMu.RUnlock()
	return h.runtime.State()
}

type shutdownService struct{ shutdown func(context.Context) error }

func (shutdownService) Start(context.Context) error          { return nil }
func (s shutdownService) Shutdown(ctx context.Context) error { return s.shutdown(ctx) }

// workerLifecycleService represents the replaceable runtime process itself.
// It has no workload ownership; hostd owns all state which survives a worker
// update.
type workerLifecycleService struct{}

func (workerLifecycleService) Start(context.Context) error    { return nil }
func (workerLifecycleService) Shutdown(context.Context) error { return nil }

type serviceGroup []Service

func (g serviceGroup) Start(ctx context.Context) error {
	started := 0
	for i, service := range g {
		if err := service.Start(ctx); err != nil {
			for j := started - 1; j >= 0; j-- {
				_ = g[j].Shutdown(ctx)
			}
			return err
		}
		started = i + 1
	}
	return nil
}

func (g serviceGroup) Shutdown(ctx context.Context) error {
	var result error
	for i := len(g) - 1; i >= 0; i-- {
		result = errors.Join(result, g[i].Shutdown(ctx))
	}
	return result
}

type lockedReader struct {
	mu     sync.Mutex
	reader io.Reader
}

func (r *lockedReader) Read(buffer []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reader.Read(buffer)
}

type runtimeHealthSource struct {
	mu      sync.RWMutex
	runtime *Runtime
	dynamic map[string]capabilityHealthProvider
}

type capabilityHealthProvider interface {
	CapabilityHealth() health.Capability
}

func (s *runtimeHealthSource) set(runtime *Runtime, components []Component) {
	dynamic := make(map[string]capabilityHealthProvider)
	for _, component := range components {
		if provider, ok := component.Service.(capabilityHealthProvider); ok {
			dynamic[component.Capability] = provider
		}
	}
	s.mu.Lock()
	s.runtime, s.dynamic = runtime, dynamic
	s.mu.Unlock()
}
func (s *runtimeHealthSource) Snapshot() (snapshot health.Snapshot) {
	s.mu.RLock()
	runtime := s.runtime
	dynamic := make(map[string]capabilityHealthProvider, len(s.dynamic))
	for capability, provider := range s.dynamic {
		dynamic[capability] = provider
	}
	s.mu.RUnlock()
	if runtime != nil {
		snapshot = runtime.Health()
		for capability, provider := range dynamic {
			snapshot.Capabilities[capability] = provider.CapabilityHealth()
		}
	}
	return snapshot
}

// browserInspector keeps a nil service a nil interface so the dispatcher
// advertises inspector.v1 only when the inspector is configured.
func browserInspector(service *inspectorapi.Service) server.BrowserInspector {
	if service == nil {
		return nil
	}
	return service
}

func init() {
	// A runtime store reset (an older release's schema, or corruption) is reported, not a crash, so support can
	// see it under the machine's support reference.
	store.ResetReporter = func(ctx context.Context, _ string) {
		errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "runtime_lifecycle", "lifecycle", "service_failed", store.ErrStateReset)
	}
}

// transferCreateAllowed is the host's rule for a new incoming batch: the signed credential names this machine, the
// sender and source; the batch lands here, or is held for a terminal session's client or for the one app the
// credential names (an app never listens, so it collects the files itself). An app's collection credential only
// downloads: it never creates a batch here.
func transferCreateAllowed(machineID string, authorization server.Authorization, request server.CreateFileTransferRequest) bool {
	return authorization.MachineID == machineID && authorization.UserID != "" && authorization.TransferDirection != "receive" &&
		request.SourceMachineID == authorization.SourceMachineID && request.InitiatingUserID == authorization.UserID &&
		(request.DestinationMachineID == machineID || request.SessionID != "" && authorization.SessionID == request.SessionID) &&
		(authorization.DeliveryClientID == "" || request.DestinationMachineID == authorization.DeliveryClientID) &&
		(authorization.RequestHash == "" || authorization.RequestID != "" && authorization.IdempotencyKey == request.BatchID && approvedFiles(authorization, request))
}

// approvedFiles reports whether the batch is exactly the sealed list the recipient approved: the credential names the
// list by its digest and says how many files of which total size were approved, and the sender hands over the key that
// opens it.
func approvedFiles(authorization server.Authorization, request server.CreateFileTransferRequest) bool {
	approved, err := storedmanifest.OpenManifestWithKey(authorization.RequestID, authorization.RequestHash, request.SealedManifest, request.ManifestKey)
	return err == nil && storedfiles.Declared(approved, authorization.ApprovedFiles, authorization.ApprovedBytes) && slices.EqualFunc(approved, request.Files, func(one storedfiles.File, file filetransfer.File) bool {
		return one.Basename == file.Basename && one.Size == file.Size && one.SHA256 == file.SHA256
	})
}

// deliveryClient is who collects a batch held here: nobody for this machine's own Inbox, the app the credential
// names, else the terminal session's active writer on the destination machine.
func deliveryClient(machineID string, authorization server.Authorization, request server.CreateFileTransferRequest, recipient func(sessionID, machineID string) (string, error)) (string, error) {
	if request.DestinationMachineID == machineID {
		return "", nil
	}
	if authorization.DeliveryClientID != "" {
		return authorization.DeliveryClientID, nil
	}
	return recipient(request.SessionID, request.DestinationMachineID)
}
