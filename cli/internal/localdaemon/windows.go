//go:build windows

package localdaemon

import (
	"context"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/health"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/machineevents"
	"net"
	"net/http"
	"net/netip"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/appidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/netlatency"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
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
	// MachineDomains are the domains machine names work under here (daemoncmd Coordinator.MachineDomains).
	MachineDomains func(ctx context.Context, machines []api.UserMachine) []sshnames.Domain
	// ShortHosts are the published LAN hosts reached without a machine's name (lanroute.Router.Short).
	ShortHosts func() []string
}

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
	OwnerSID         string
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
	// NativeTransport reports the native runtime's paths and relay status for pb status (F21-06).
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
