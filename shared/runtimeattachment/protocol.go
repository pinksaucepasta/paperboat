// Package runtimeattachment defines the machine, server and edge carrier wire contract.
package runtimeattachment

import (
	"encoding/json"
	"time"
)

const Schema = "paperboat.runtime-carrier/v1"
const RouteKind = "runtime_https_wss"

// Capabilities (PLAN 3a). An agent advertises them in Request.Capabilities and an edge in EdgeRequest.Capabilities; the
// server sends tunnel routes to an edge only when both did.
const (
	// CapabilityEndpoints: the agent serves its tunnels' routes on its runtime carriers.
	CapabilityEndpoints = "endpoints"
	// CapabilityTunnelEndpoints (with CapabilityEndpoints): an agent serves its tunnels' routes on
	// its runtime carriers, and an edge serves tunnel routes whose replica is an agent's runtime
	// carrier. A tunnel moves onto the engine only when its agent and every edge it holds carriers
	// to advertise it; until then it keeps its own connector.
	CapabilityTunnelEndpoints = "tunnel_endpoints"
)

// DrainLimit bounds how long a retiring generation (pb update) keeps serving what it already holds, as
// nginx's worker_shutdown_timeout bounds a graceful shutdown. For browser terminals on its runtime carriers:
// the host closes its carriers at it and the edge holds the replaced runtime admission no longer; each
// browser still on it then reconnects at once to the new generation (terminalend.Moved).
const DrainLimit = 6 * time.Hour
const MaximumEdgeCandidates = 32

// MaximumRegionCarriers is how many edge nodes of a workspace's two regions one machine holds a carrier to: at most 2 of each region.
const MaximumRegionCarriers = 4

// MaximumManagedTerminalCarriers is how many of Paperboat's managed edges a self-hosted-only workspace's machine holds for browser
// terminals next to its own regions, in different managed regions when there are two: the first is the active terminal edge, the
// second its failover, so one of them going down does not take terminals down.
const MaximumManagedTerminalCarriers = 2

// MaximumCarriers adds the managed terminal edges a self-hosted-only workspace holds next to its own regions.
const MaximumCarriers = MaximumRegionCarriers + MaximumManagedTerminalCarriers + MaximumTunnelTeams*MaximumRegionCarriers

// MaximumTunnelTeams is how many teams, besides the workspace it is in, one machine runs tunnels for: each adds up to
// MaximumRegionCarriers carriers to the team's nodes. Six teams are 30 carriers at most, about 3 MB of memory and one keepalive a second.
// The same number is in migration 1239 (machine_tunnel_teams_v1).
const MaximumTunnelTeams = 6

const HostPath = "/v1/runtime/carrier-attachment"
const EdgePullPath = "/v1/edge/runtime/carrier-admissions"
const EdgeObservePath = "/v1/edge/runtime/carrier-observations"

// EdgeTunnelChangesPath is held until a tunnel route assigned to the asking edge changes (TunnelChanges), so a new tunnel is
// served everywhere at once instead of at each edge's next pull of its routes.
const EdgeTunnelChangesPath = "/v1/edge/runtime/tunnel-changes"

// HostTunnelsPath returns, to an agent that serves tunnel endpoints, its tunnels on the engine with
// their active config snapshots (the routes and their origins), so it can forward their streams.
const HostTunnelsPath = "/v1/runtime/endpoint-tunnels"

// HostTunnelOriginHealthPath takes the agent's report of whether each tunnel route's local app is
// reachable. The machine proof binds the body; only routes of tunnels this machine serves count.
const HostTunnelOriginHealthPath = HostTunnelsPath + "/origin-health"

// MaximumOriginHealthRoutes bounds one origin health report.
const MaximumOriginHealthRoutes = 256

// OriginHealthRoute is one route's origin state. State is "reachable" or "unreachable"; Code names
// why an unreachable origin is down: refused, timeout, unreachable, tls, redirect_loop, certificate_changed or blocked;
// a reachable one has none, or udp_over_tcp.
type OriginHealthRoute struct {
	TunnelID string `json:"tunnel_id"`
	RouteID  string `json:"route_id"`
	State    string `json:"state"`
	Code     string `json:"code,omitempty"`
	// CertificatePin ("sha256:<hex>") is the certificate behind code tls, when the app showed one nobody vouches for.
	CertificatePin string `json:"certificate_pin,omitempty"`
}

type OriginHealthRequest struct {
	Routes []OriginHealthRoute `json:"routes"`
}

// TunnelsRequest asks for the calling machine's engine tunnels; the machine proof binds it.
type TunnelsRequest struct {
	OperationID string `json:"operation_id"`
	// Captured are the routes the machine keeps a capture setting for; the answer names those that are gone.
	Captured []string `json:"captured,omitempty"`
}

// MaximumCapturedRoutes bounds TunnelsRequest.Captured.
const MaximumCapturedRoutes = 2000

// EngineTunnel is one tunnel the agent serves on its runtime carriers.
type EngineTunnel struct {
	TunnelID          string `json:"tunnel_id"`
	ConfigGeneration  uint64 `json:"config_generation"`
	ConfigContentHash string `json:"config_content_hash"`
	// RouteGenerations are the current generations an inspector credential binds a capture to; the agent stamps
	// them on each route's captures so replay authorizes.
	RouteGenerations map[string]uint64 `json:"route_generations"`
	// Snapshot is the tunnel's active config snapshot (paperboat.tunnel/v1), as a
	// connector would receive it.
	Snapshot json.RawMessage `json:"snapshot"`
	// ClosedRoutes are routes of the snapshot the machine must not serve now: their published service is gone, or closed to the owner.
	ClosedRoutes []string `json:"closed_routes,omitempty"`
	// EdgeNodeIDs are the edges the tunnel is assigned to: those of its own workspace. The machine serves it on no other carrier, so an edge
	// of another workspace cannot open it.
	EdgeNodeIDs []string `json:"edge_node_ids"`
	// Lease is set while the tunnel is temporary: the machine serves it only as long as its owner runs here.
	Lease *TunnelLease `json:"lease,omitempty"`
}

// TunnelLease says who on the machine holds a temporary tunnel open and until when.
type TunnelLease struct {
	// AccountID owns the tunnel; Generation is the tunnel's, for the request that ends it.
	AccountID        string       `json:"account_id"`
	Generation       int64        `json:"generation"`
	OwnerSessionID   string       `json:"owner_session_id"`
	OwnerSessionKind string       `json:"owner_session_kind"`
	LeaseDeadline    time.Time    `json:"lease_deadline"`
	UserDeadline     *time.Time   `json:"user_deadline,omitempty"`
	Lazy             *LazyBinding `json:"lazy,omitempty"`
}

// LazyBinding pins an on-demand tunnel to the policy, installation and daemon start it was opened for.
type LazyBinding struct {
	PolicyID               string `json:"policy_id"`
	PolicyGeneration       int64  `json:"policy_generation"`
	InstallationGeneration int64  `json:"installation_generation"`
	BootID                 string `json:"boot_id"`
}

type EdgeCandidate struct {
	NodeID        string `json:"node_id"`
	ProcessEpoch  string `json:"process_epoch"`
	Region        string `json:"region"`
	FailureDomain string `json:"failure_domain"`
	ProbeAddress  string `json:"probe_address"`
	// MeasureOnly: an edge of a region outside the workspace's pair. The machine reports its connect time, which may bring the region
	// into the pair, and never prefers it.
	MeasureOnly bool `json:"measure_only,omitempty"`
	// RelayNodeID is the relay on the same machine, if it has one: ProbeAddress is then the relay's port, and the one time counts for both.
	RelayNodeID string `json:"relay_node_id,omitempty"`
}

type EdgePreference struct {
	PrimaryNodeID         string `json:"primary_node_id"`
	PrimaryProcessEpoch   string `json:"primary_process_epoch"`
	SecondaryNodeID       string `json:"secondary_node_id,omitempty"`
	SecondaryProcessEpoch string `json:"secondary_process_epoch,omitempty"`
}

// EdgeLatency is the machine's measured connect time to one server-issued edge candidate. The
// server accepts it only for a candidate it issued; it is display data and never confers access.
type EdgeLatency struct {
	NodeID          string `json:"node_id"`
	ProcessEpoch    string `json:"process_epoch"`
	RTTMilliseconds int64  `json:"rtt_ms"`
}

// MaximumLatencyMilliseconds bounds an accepted measurement; slower paths are reported as failed probes.
const MaximumLatencyMilliseconds = 10000

type Request struct {
	OperationID            string          `json:"operation_id"`
	ProcessID              string          `json:"process_id"`
	WorkerGeneration       uint64          `json:"worker_generation"`
	InstallationGeneration uint64          `json:"installation_generation"`
	RuntimeListenPort      int32           `json:"runtime_listen_port"`
	EdgePreference         *EdgePreference `json:"edge_preference,omitempty"`
	ActiveEdgeNodeID       string          `json:"active_edge_node_id,omitempty"`
	ActiveEdgeProcessEpoch string          `json:"active_edge_process_epoch,omitempty"`
	EdgeLatency            []EdgeLatency   `json:"edge_latency,omitempty"`
	Capabilities           []string        `json:"capabilities,omitempty"`
}
type Binding struct {
	AccountID                            string `json:"account_id"`
	HostID                               string `json:"host_id"`
	TunnelID                             string `json:"tunnel_id"`
	ConnectorID                          string `json:"connector_id"`
	SessionID                            string `json:"session_id"`
	ProcessGeneration                    uint64 `json:"process_generation"`
	ConfigGeneration                     uint64 `json:"config_generation"`
	RouteID                              string `json:"route_id"`
	RouteGeneration                      uint64 `json:"route_generation"`
	InstallationGeneration               uint64 `json:"installation_generation"`
	EdgeNodeID                           string `json:"edge_node_id"`
	EdgeProcessEpoch                     string `json:"edge_process_epoch"`
	EdgeCarrierServerSPKISHA256          string `json:"edge_carrier_server_spki_sha256"`
	EdgeCarrierServerCertificateChainPEM string `json:"edge_carrier_server_certificate_chain_pem"`
	MachineIdentityPublicKey             string `json:"machine_identity_public_key"`
	MachineIdentityThumbprint            string `json:"machine_identity_thumbprint"`
}
type Admission struct {
	Schema               string   `json:"schema"`
	Binding              Binding  `json:"binding"`
	AttachmentGeneration uint64   `json:"attachment_generation"`
	ConfigContentHash    string   `json:"config_content_hash"`
	EdgeEndpoints        []string `json:"edge_endpoints"`
	// EdgeAddress is where the server verified a workspace's own edge answers: dialed before the host of EdgeEndpoints, which TLS
	// still verifies (as peernetwork.RegionalNode does for relays). Empty for Paperboat's edges.
	EdgeAddress   string    `json:"edge_address,omitempty"`
	Hostname      string    `json:"hostname"`
	RouteKind     string    `json:"route_kind"`
	RouteRevision uint64    `json:"route_revision"`
	ExpiresAt     time.Time `json:"expires_at"`
	// Draining: the machine moved to other edges and this carrier is kept only for what it already serves, for at most
	// DrainLimit. The edge sends new visitors to the others. The server says it explicitly and only for a move: a
	// carrier it stops listing (revoked, removed, deleted, ended) is cut at once.
	Draining bool `json:"draining,omitempty"`
}
type HostAdmission struct {
	Admission
	EdgeCandidates []EdgeCandidate `json:"edge_candidates"`
	Backup         *Admission      `json:"backup,omitempty"`
	// More are the carriers after the primary and the backup: up to MaximumRegionCarriers nodes of the workspace's
	// regions in all, and for a self-hosted-only workspace up to MaximumManagedTerminalCarriers managed edges
	// for terminals in front of its own servers. The last ones are those to the nodes of the teams it runs tunnels for (MaximumTunnelTeams).
	More []Admission `json:"more,omitempty"`
	// TerminalEdgeNodeIDs are the edges whose carriers may carry browser terminals (the runtime route's streams):
	// Paperboat's managed edges, never a customer-run one. The machine serves terminals on no other carrier. Always present, empty when no managed edge is available.
	TerminalEdgeNodeIDs    []string `json:"terminal_edge_node_ids"`
	ActiveEdgeNodeID       string   `json:"active_edge_node_id,omitempty"`
	ActiveEdgeProcessEpoch string   `json:"active_edge_process_epoch,omitempty"`
	// TunnelEndpointsServed: every edge of this attachment also serves tunnel routes on these
	// carriers, so the agent serves its tunnels here instead of running their connectors.
	TunnelEndpointsServed bool `json:"tunnel_endpoints_served,omitempty"`
	// TunnelEdges changes when the tunnels of one of the machine's workspaces are on other edges: the agent then asks for its tunnels
	// (EngineTunnel.EdgeNodeIDs) again.
	TunnelEdges string `json:"tunnel_edges,omitempty"`
}

// Place sets the i-th carrier of the answer: the primary, the backup, then More.
func (h *HostAdmission) Place(i int, a Admission) {
	switch i {
	case 0:
		h.Admission = a
	case 1:
		h.Backup = &a
	default:
		h.More = append(h.More, a)
	}
}

type Observation struct {
	RouteID              string `json:"route_id"`
	AttachmentGeneration uint64 `json:"attachment_generation"`
	SessionID            string `json:"session_id"`
	Ready                bool   `json:"ready"`
}

// ObservationAnswer names the reported routes whose observation the server did not store: their carrier or assignment was
// replaced, or is not valid yet. The edge reports them again; every other one is reported again only when it changes.
type ObservationAnswer struct {
	StaleRouteIDs []string `json:"stale_route_ids"`
}

type EdgeRequest struct {
	NodeID       string        `json:"edge_node_id"`
	ProcessEpoch string        `json:"process_epoch"`
	Observations []Observation `json:"observations,omitempty"`
	Capabilities []string      `json:"capabilities,omitempty"`
	// Since is the cursor of the edge's last answer of the same pull: the server answers only what changed since it. Empty
	// asks for a full set.
	Since string `json:"since,omitempty"`
	// WaitMilliseconds, on a tunnel change pull, asks the server to hold an answer that has nothing to report for
	// up to this long, until a write to the edge's assignments (0..MaximumChangeWaitMilliseconds).
	WaitMilliseconds int64 `json:"wait_ms,omitempty"`
}

// MaximumChangeWaitMilliseconds bounds EdgeRequest.WaitMilliseconds.
const MaximumChangeWaitMilliseconds = 25000

// TunnelChanges answers a tunnel change pull: which tunnel routes assigned to this edge changed since the cursor, so the
// edge reads those routes at once. Everything (a new or old cursor, or too many changes to name) means all of them.
type TunnelChanges struct {
	Schema     string   `json:"schema"`
	Cursor     string   `json:"cursor"`
	Everything bool     `json:"everything"`
	RouteIDs   []string `json:"route_ids"`
}

// MaximumChangedRoutes is how many routes a TunnelChanges names.
const MaximumChangedRoutes = 256

// Snapshot requires an explicit admissions array, including when empty.
// A nil pointer identifies an absent/null incomplete snapshot on decode.
type Snapshot struct {
	Schema     string       `json:"schema"`
	Complete   bool         `json:"complete"`
	Admissions *[]Admission `json:"admissions"`
	// Cursor is sent back as Since next time. An answer with Complete false is a delta: Admissions are added or replaced,
	// RemovedRouteIDs dropped, and every kept admission now expires at ExpiresAt.
	Cursor          string     `json:"cursor,omitempty"`
	RemovedRouteIDs []string   `json:"removed_route_ids,omitempty"`
	ExpiresAt       *time.Time `json:"expires_at,omitempty"`
}

// ValidCapabilities accepts what an agent or an edge may advertise: no capabilities, CapabilityEndpoints, or
// CapabilityEndpoints with CapabilityTunnelEndpoints, each at most once.
func ValidCapabilities(values []string) bool {
	switch len(values) {
	case 0:
		return true
	case 1:
		return values[0] == CapabilityEndpoints
	case 2:
		return values[0] == CapabilityEndpoints && values[1] == CapabilityTunnelEndpoints ||
			values[1] == CapabilityEndpoints && values[0] == CapabilityTunnelEndpoints
	}
	return false
}

// HasCapability reports whether values contains capability.
func HasCapability(values []string, capability string) bool {
	for _, value := range values {
		if value == capability {
			return true
		}
	}
	return false
}
