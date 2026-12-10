//go:build windows

package localdaemon

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"net"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

type ManagedSSHConfig struct {
	ServerURL            string
	Auth                 config.AuthSource
	Store                config.ProfileStore
	AccountID            string
	CLIClientSessionID   string
	Home                 string
	RuntimeDirectory     string
	Executable           string
	OwnerUID             uint32
	InheritedAgentSocket string
}

type DaemonConfig struct {
	// PeerDiagnostics asks hostd or its worker for a profile or its drop counts.
	PeerDiagnostics  procdiag.Peer
	MachineEvents    func(context.Context, localapi.MachineEventPush) error
	Paths            localapi.Paths
	Source           MachineSource
	OwnerUID         int
	OwnerGID         int
	OwnerSID         string
	RefreshInterval  time.Duration
	RequestTimeout   time.Duration
	Clock            func() time.Time
	ManagedSSH       *ManagedSSHConfig
	OpenPeerStream   func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (net.Conn, error)
	ProbePeer        func(context.Context, localapi.Peer, localapi.PeerStreamRequest) (localapi.PeerProbeResult, error)
	InspectorRequest func(context.Context, localapi.Peer, localapi.InspectorRequest) (localapi.InspectorResult, error)
	RelayInventory   func(context.Context) (localapi.RelayInventory, error)
	// WorkerOpenSSH counts the managed SSH connections the hostd worker bridges (reported with the open connections).
	WorkerOpenSSH func(context.Context) (int, error)
	// HostFileTransfers counts the incoming file transfers the host side serves; RecipeEnroll enrolls this machine
	// from a recipe token. Both are set by the host child (localapi.ServerConfig).
	HostFileTransfers func(context.Context) (int, error)
	RecipeEnroll      func(context.Context, localapi.RecipeEnrollRequest) (localapi.RecipeEnrollResult, error)
	// NativeTransport reports the native runtime's paths and relay status for pb status (F21-06).
	NativeTransport         func() tunnel.NativeTransport
	InvalidatePeerAuthority func(string)
	WarmPeerMetadata        func(context.Context, []api.UserMachine) error
	IssuePeerStream         func(context.Context, localapi.PeerStreamRequest) (localapi.PeerStreamRequest, error)
	FileTransfers           localapi.FileTransferBroker
	ReconcileMachines       func(context.Context, []api.UserMachine) error
	OnMachines              func(context.Context, []api.UserMachine)
	// SharedSSHMachines are machines teams shared for managed SSH, added to the OpenSSH aliases only.
	SharedSSHMachines func() []api.UserMachine
	// InventoryEvents wakes the machine inventory refresh when the server reports a change.
	InventoryEvents *machineevents.Subscription
	// AccessEvents wakes it at once for an access change (see InventoryConfig.AccessEvents).
	AccessEvents *machineevents.Subscription
	// LocalAccessChanged wakes it when a local access step clears or fails (see InventoryConfig.Nudge).
	LocalAccessChanged <-chan struct{}
	// CredentialsEnded is read by the Unix daemon only (it closes open peer streams at sign-out); the Windows local API
	// is not wired to it yet (Windows follows the launch).
	CredentialsEnded func() bool
	// Steps is the daemon's step tracker: start steps and background loops that are failing show in the
	// snapshot's health (applySteps).
	Steps *health.Registry
}

func Run(ctx context.Context, config DaemonConfig) error { return runWindowsDaemon(ctx, config) }

// CurrentUserPaths returns the stable per-user state layout. Windows has no
// numeric UID, so the path resolver receives a validated non-negative marker;
// authorization is carried by the current user's SID through DaemonConfig and
// the named-pipe server.
func CurrentUserPaths() (localapi.Paths, error) { return localapi.CurrentPaths(0) }

// CurrentUserSID is exported for callers that construct a daemon explicitly
// or need to display the enrolled Windows owner in diagnostics.
func CurrentUserSID() (string, error) { return currentWindowsUserSID() }

func InstallSystemService(ctx context.Context, executable, configPath, serverURL string) error {
	return installWindowsCurrentUserService(ctx, executable, configPath, serverURL)
}

// WindowsOwnerServiceRunning verifies the SID-bound daemon owner record and
// process identity before reporting that the enrolled user's daemon is live.
// It is used by the LocalSystem updater before replacing the managed binary.
func WindowsOwnerServiceRunning(lockPath, ownerSID string) (bool, error) {
	return windowsOwnerServiceRunning(lockPath, ownerSID)
}

// StopWindowsOwnerService stops the dedicated SCM service when installed,
// ends the legacy scheduled task for pre-migration installations, and
// terminates only the exact SID-bound daemon process recorded in lockPath.
func StopWindowsOwnerService(ctx context.Context, lockPath, ownerSID string) error {
	return stopWindowsOwnerService(ctx, lockPath, ownerSID)
}

// StartWindowsOwnerService starts the dedicated SCM service. Older installs
// temporarily fall back to their fixed scheduled task until migration has
// completed.
func StartWindowsOwnerService(ctx context.Context, ownerSID string) error {
	return startWindowsOwnerService(ctx, ownerSID)
}
