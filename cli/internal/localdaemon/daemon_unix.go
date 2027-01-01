//go:build darwin || linux

// Package localdaemon runs the daemon of the signed-in user: it holds the account's inventory and connections and
// answers local requests.
package localdaemon

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/causetext"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type DaemonConfig struct {
	// PeerDiagnostics asks hostd or its worker for a profile or its drop counts.
	PeerDiagnostics  procdiag.Peer
	MachineEvents    func(context.Context, localapi.MachineEventPush) error
	Measure          func(context.Context, []netlatency.Target) []netlatency.Measurement
	ServerRelay      http.Handler // localapi.ServerConfig.ServerRelay
	Paths            localapi.Paths
	Source           MachineSource
	OwnerUID         int
	OwnerGID         int
	RefreshInterval  time.Duration
	RequestTimeout   time.Duration
	Clock            func() time.Time
	ManagedSSH       *ManagedSSHConfig
	OpenPeerStream   func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error)
	ProbePeer        func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (localapi.PeerProbeResult, error)
	InspectorRequest func(context.Context, localapi.Peer, localapi.InspectorRequest) (localapi.InspectorResult, error)
	RelayInventory   func(context.Context) (localapi.RelayInventory, error)
	// LAN is the LAN route table the one PAC + proxy and ssh use (lanroute.Router). Optional.
	LAN localapi.LANBroker
	// WorkerOpenSSH counts the managed SSH connections the hostd worker bridges (reported with the open connections).
	WorkerOpenSSH func(context.Context) (int, error)
	// Whois names the visitor of an open private connection to an app (localapi.ServerConfig.Whois).
	Whois func(context.Context, string, netip.AddrPort) (appidentity.Visitor, error)
	// HostFileTransfers counts the incoming file transfers the host side serves; RecipeEnroll enrolls this machine
	// from a recipe token. Both are set by the host child (localapi.ServerConfig).
	HostFileTransfers func(context.Context) (int, error)
	RecipeEnroll      func(context.Context, localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error)
	// UpdateGate forwards paperboatd's update gate requests to the worker (localapi.ServerConfig.UpdateGate).
	UpdateGate func(context.Context, []byte) ([]byte, error)
	// NativeTransport reports the native runtime's paths and relay status for pb status.
	NativeTransport         func() tunnel.NativeTransport
	InvalidatePeerAuthority func(string)
	WarmPeerMetadata        func(context.Context, []api.UserMachine) error
	IssuePeerStream         func(context.Context, localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error)
	FileTransfers           localapi.FileTransferBroker
	ReconcileMachines       func(context.Context, []api.UserMachine, Reads) error
	// ApplyWorkspace names local machines after a just saved workspace (see InventoryConfig.ApplyWorkspace).
	ApplyWorkspace func(context.Context) bool
	OnMachines     func(context.Context, []api.UserMachine)
	// SharedSSHMachines are machines teams shared for managed SSH, added to the OpenSSH aliases only.
	SharedSSHMachines func() []api.UserMachine
	// InventoryEvents wakes the machine inventory refresh when the server reports a change.
	InventoryEvents *machineevents.Subscription
	// AccessEvents wakes it at once for an access change (see InventoryConfig.AccessEvents).
	AccessEvents *machineevents.Subscription
	// PresenceEvents: see InventoryConfig.PresenceEvents.
	PresenceEvents *machineevents.Subscription
	// InboxEvents reads the Team Inbox counts again (see InventoryConfig.InboxEvents).
	InboxEvents *machineevents.Subscription
	// LocalAccessChanged wakes it when a local access step clears or fails (see InventoryConfig.Nudge).
	LocalAccessChanged <-chan struct{}
	// Steps is the daemon's step tracker: start steps and background loops that are failing show in the
	// snapshot's health (applySteps).
	Steps *health.Registry
	// CredentialsEnded closes every open peer stream when this computer's sign-in is gone (localapi.ServerConfig).
	CredentialsEnded func() bool
}

func Run(ctx context.Context, config DaemonConfig) (runErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if supportref.FromContext(ctx) == "" {
		ctx = supportref.WithContext(ctx, supportref.New())
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	if config.Source == nil || config.OwnerUID < 0 || config.OwnerGID < 0 || config.Paths.SocketPath == "" || config.Paths.LockPath == "" {
		return ErrInvalidInventoryConfig
	}
	lock, err := acquireProcessLock(config.Paths.LockPath, config.OwnerUID)
	if err != nil {
		return err
	}
	defer func() { runErr = daemonCleanupFailure(runErr, lock.Close()) }()
	if closer, ok := config.FileTransfers.(interface{ Close() error }); ok {
		defer func() { runErr = daemonCleanupFailure(runErr, closer.Close()) }()
	}
	recorder := diagnostics.FromContext(ctx)
	ownedRecorder := recorder == nil
	if ownedRecorder {
		recorder, err = diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: filepath.Join(config.Paths.StateRoot, "diagnostics"), OwnerUID: config.OwnerUID, Clock: config.Clock})
		if err != nil {
			return err
		}
	}
	ctx = diagnostics.WithRecorder(ctx, recorder)
	authorityInvalidator := NewMachineAuthorityInvalidator(config.InvalidatePeerAuthority)
	reference := supportref.FromContext(ctx)
	if err := recorder.RecordWithSupportReference("daemon", "lifecycle", "info", reference, map[string]string{"state": "starting"}); err != nil {
		if ownedRecorder {
			err = errors.Join(err, recorder.Close())
		}
		return err
	}
	defer func() {
		runErr = daemonCleanupFailure(runErr, recorder.RecordWithSupportReference("daemon", "lifecycle", "info", reference, map[string]string{"state": "stopping"}))
		if ownedRecorder {
			runErr = daemonCleanupFailure(runErr, recorder.Close())
		}
	}()
	// Managed SSH starts from the first inventory refresh, after the local API serves (managedSSHOwner).
	var managedSSH *managedSSHOwner
	if config.ManagedSSH != nil {
		managedSSH = &managedSSHOwner{lifetime: ctx, config: *config.ManagedSSH, start: StartManagedSSH, report: func(reportCtx context.Context, startErr error) {
			reportManagedSSHStartup(reportCtx, config.Source, recorder, startErr)
		}}
		defer func() { runErr = daemonCleanupFailure(runErr, managedSSH.close()) }()
	}

	observeSSHRefresh := maintenanceObserver(ctx, recorder, "managed_ssh")
	observePeerMetadata := maintenanceObserver(ctx, recorder, "peer_metadata")
	diagnosticClock := config.Clock
	if diagnosticClock == nil {
		diagnosticClock = time.Now
	}
	// Local diagnostics must be available while remote inventory is reconciling.
	store, err := localapi.NewSnapshotStore(&localapi.Snapshot{
		Schema: localapi.SnapshotSchemaV1, Generation: 1,
		ObservedAt: diagnosticClock().UTC(), DaemonState: "starting", DaemonVersion: buildinfo.Version,
	})
	if err != nil {
		return err
	}
	diagnosticAPI := &diagnosticService{recorder: recorder, snapshots: store, stateRoot: config.Paths.StateRoot, ownerUID: config.OwnerUID, clock: diagnosticClock, peer: config.PeerDiagnostics}
	inventory, err := NewInventory(InventoryConfig{Source: config.Source, Store: store, RefreshInterval: config.RefreshInterval, RequestTimeout: config.RequestTimeout, Clock: config.Clock, ReconcileMachines: config.ReconcileMachines, ApplyWorkspace: config.ApplyWorkspace, Events: config.InventoryEvents, AccessEvents: config.AccessEvents, PresenceEvents: config.PresenceEvents, InboxEvents: config.InboxEvents, WarmPeers: peerWarmer(config.WarmPeerMetadata, config.RequestTimeout, observePeerMetadata), Nudge: config.LocalAccessChanged, CachePath: inventoryCachePath(config.Paths.StateRoot), OnRefresh: inventoryRefreshObserver(ctx, recorder), OnMachines: func(refreshCtx context.Context, machines []api.UserMachine) {
		if config.OnMachines != nil {
			config.OnMachines(refreshCtx, machines)
		}
		authorityInvalidator.Observe(machines)
		if managedSSH != nil {
			sshCtx, cancelSSH := context.WithTimeout(refreshCtx, 15*time.Second)
			sshMachines := machines
			if config.SharedSSHMachines != nil {
				sshMachines = withSharedSSHMachines(machines, config.SharedSSHMachines())
			}
			observeSSHRefresh(managedSSH.refresh(sshCtx, sshMachines))
			publishSSHNames(store, managedSSH.names())
			cancelSSH()
		}
	}})
	if err != nil {
		return err
	}
	if managedSSH != nil {
		managedSSH.onStarted = inventory.LocalChange
	}
	observations, err := NewObservationStore(ObservationConfig{Store: store, OwnerUID: config.OwnerUID, Clock: config.Clock})
	if err != nil {
		return err
	}
	network, stopNetwork, err := startNetworkStatus(inventory.RequestRefresh)
	if err != nil {
		return err
	}
	defer stopNetwork()
	source := snapshotSource{Inventory: inventory, transport: config.NativeTransport, network: network, steps: config.Steps}
	diagnosticAPI.snapshots = source
	vaultCustody := localapi.NewVaultCustodyStore()
	defer func() { runErr = daemonCleanupFailure(runErr, vaultCustody.Close()) }()
	server, err := localapi.NewServer(localapi.ServerConfig{
		MachineEvents: config.MachineEvents,
		Measure:       config.Measure,
		ServerRelay:   config.ServerRelay,
		RecordCause: func(operation, supportReference string, causeErr error) {
			_ = causetext.Record(filepath.Join(config.Paths.StateRoot, "diagnostics"), "last-daemon-failure.txt", operation, supportReference, causeErr)
		},
		SocketPath:        config.Paths.SocketPath,
		OwnerUID:          config.OwnerUID,
		OwnerGID:          config.OwnerGID,
		Source:            source,
		Completions:       inventory,
		Identity:          localIdentity(inventory),
		Diagnostics:       diagnosticAPI,
		Observations:      observations,
		PeerStreams:       peerStreamBroker{open: config.OpenPeerStream, issue: config.IssuePeerStream},
		SignedOut:         inventory.SignedOut,
		CredentialsEnded:  config.CredentialsEnded,
		PeerProbes:        peerProbeBroker{probe: config.ProbePeer},
		InspectorRequests: inspectorBroker(config.InspectorRequest),
		RecordingControl:  RecordingControl,
		RelayInventory:    config.RelayInventory,
		LAN:               config.LAN,
		FileTransfers:     config.FileTransfers,
		WorkerOpenSSH:     config.WorkerOpenSSH,
		Whois:             config.Whois,
		HostFileTransfers: config.HostFileTransfers,
		UpdateGate:        config.UpdateGate,
		RecipeEnroll:      config.RecipeEnroll,
		VaultCustody:      vaultCustody,
		Stale:             lock,
	})
	if err != nil {
		return err
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 3)
	go func() { defer safego.Report(); results <- server.Run(runCtx) }()
	go func() { defer safego.Report(); results <- inventory.Run(runCtx) }()
	go func() { defer safego.Report(); results <- observations.Run(runCtx) }()
	first := <-results
	cancel()
	_ = vaultCustody.Close()
	remaining := []error{<-results, <-results}
	return errors.Join(first, remaining[0], remaining[1], ctx.Err())
}

type peerStreamBroker struct {
	open  func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error)
	issue func(context.Context, localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error)
}

type peerProbeBroker struct {
	probe func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (localapi.PeerProbeResult, error)
}

func (b peerProbeBroker) ProbePeer(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (localapi.PeerProbeResult, error) {
	if b.probe == nil {
		return localapi.PeerProbeResult{}, errors.New("peer probe broker is unavailable")
	}
	return b.probe(ctx, peer, request)
}

func (b peerStreamBroker) OpenPeerStream(ctx context.Context, peer localapi.Peer, request localapi.PeerStreamRequest) (net.Conn, error) {
	if request.Credential == "" && !request.Resume && !request.Offline {
		if b.issue == nil {
			return nil, ErrInvalidInventoryConfig
		}
		var err error
		request, err = b.issue(ctx, request)
		if err != nil {
			return nil, err
		}
	}
	if b.open == nil {
		return nil, errors.New("peer stream broker is unavailable")
	}
	return b.open(ctx, peer, request)
}

func CurrentUserPaths() (localapi.Paths, error) {
	return localapi.CurrentPaths(os.Geteuid())
}
