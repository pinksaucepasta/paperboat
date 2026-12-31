package localapi

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
	"github.com/pinksaucepasta/paperboat/shared/peerconsumer"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"github.com/pinksaucepasta/paperboat/shared/sshnames"
)

const (
	ProtocolV1           = "paperboat.local-api/v1"
	SnapshotSchemaV1     = "paperboat.status/v1"
	StatusEventSchemaV1  = "paperboat.status-event/v1"
	ObservationSchemaV1  = "paperboat.transport-observation/v1"
	CompletionSchemaV1   = "paperboat.completion/v1"
	PeerStreamSchemaV1   = "paperboat.peer-stream-request/v1"
	FileTransferSchemaV1 = "paperboat.file-transfer-request/v1"
	maxMachines          = 10_000
	// maxMachineStatusBytes bounds one machine's entry in a snapshot (about 700-900 B, more with several SSH host
	// keys); maxSnapshotBytes is sized from it so a snapshot of maxMachines machines fits. The
	// general 1 MiB request bound broke pb status, watch and warm resolution near 1,500 machines.
	maxMachineStatusBytes = 2 << 10
	maxSnapshotBytes      = maxMachines*maxMachineStatusBytes + 64<<10
	maxUnixSocketPath     = 100
)

// CredentialExpiredError is a server-issued credential that is expired on the server-corrected
// clock: the bounded skew allowance (serverclock.Threshold residual, verifier ClockSkew) is spent.
type CredentialExpiredError struct{ ExpiresAt time.Time }

func (e CredentialExpiredError) Error() string {
	return "the access credential from Paperboat expired before use (expired " + e.ExpiresAt.UTC().Format(time.RFC3339) +
		" on the server clock; this machine's clock offset is " + serverclock.Offset().String() + ")"
}
func (CredentialExpiredError) LocalAPICode() string { return "credential_expired" }

// ResumeUnavailableError means the daemon holds no resume secret for the terminal a resume request names (it restarted,
// the entry expired, or the host ended the attachment). The CLI then asks Paperboat for a grant and attaches normally.
type ResumeUnavailableError struct{}

func (ResumeUnavailableError) Error() string        { return "no resume secret is held for this terminal" }
func (ResumeUnavailableError) LocalAPICode() string { return "resume_unavailable" }

// DiagnosticStatus marks the answer as the designed 409 resume_unavailable refusal: the CLI asks for a fresh grant, so
// fault reporting records a rejection, not a failure.
func (ResumeUnavailableError) DiagnosticStatus() int { return 409 }

// FileTransferUnknownHandleCode is the local API code for a file transfer stream whose lease handle this daemon does not
// hold: leases live in the daemon's memory, so a restarted daemon (Windows replaces it in an update) knows none. The
// sender then prepares a new lease and resumes at the receiver's committed offset instead of retrying the dead handle.
const FileTransferUnknownHandleCode = "file_transfer_unknown_handle"

// TransferLeaseUnknownError means no lease is held for the handle a stream request names.
type TransferLeaseUnknownError struct{}

func (TransferLeaseUnknownError) Error() string {
	return "no file transfer lease is held for this handle"
}
func (TransferLeaseUnknownError) LocalAPICode() string { return FileTransferUnknownHandleCode }

type FileTransferRequest struct {
	Schema            string    `json:"schema"`
	MachineID         string    `json:"machine_id"`
	EnvironmentID     string    `json:"environment_id"`
	MachineGeneration uint64    `json:"machine_generation"`
	OperationID       string    `json:"operation_id"`
	Credential        string    `json:"credential"`
	AccessSessionID   string    `json:"access_session_id"`
	Deadline          time.Time `json:"deadline"`
	MaximumBytes      uint64    `json:"maximum_bytes"`
	// TransferMode "unlimited" restricts the transfer's streams to a direct or self-hosted relay path; "" and
	// "automatic" use any path.
	TransferMode string `json:"transfer_mode,omitempty"`
}

func (r FileTransferRequest) Validate(now time.Time) error {
	if r.TransferMode != "" && r.TransferMode != "automatic" && r.TransferMode != "unlimited" {
		return ErrInvalidConfig
	}
	if r.Schema != FileTransferSchemaV1 || !safeValue(r.MachineID) || !safeValue(r.EnvironmentID) || r.MachineGeneration == 0 || !safeValue(r.OperationID) || r.Credential == "" || len(r.Credential) > 16<<10 || !safeValue(r.AccessSessionID) || r.Deadline.IsZero() || r.Deadline.Sub(now) > 24*time.Hour || r.MaximumBytes == 0 || r.MaximumBytes > 1<<40 {
		return ErrInvalidConfig
	}
	if !r.Deadline.After(now) {
		return CredentialExpiredError{ExpiresAt: r.Deadline}
	}
	return nil
}

type FileTransferResult struct {
	Handle string
}

type PeerStreamRequest struct {
	Workspace         string          `json:"workspace,omitempty"`
	Schema            string          `json:"schema"`
	MachineID         string          `json:"machine_id"`
	EnvironmentID     string          `json:"environment_id"`
	MachineGeneration uint64          `json:"machine_generation"`
	Consumer          string          `json:"consumer"`
	OperationID       string          `json:"operation_id"`
	Credential        string          `json:"credential"`
	AccessSessionID   string          `json:"access_session_id,omitempty"`
	UsageSessionID    string          `json:"usage_session_id,omitempty"`
	Deadline          time.Time       `json:"deadline"`
	MaximumBytes      uint64          `json:"maximum_bytes"`
	Payload           json.RawMessage `json:"payload,omitempty"`
	// Deadline is the credential's expiry on the server clock; producers and validators use serverclock, so a skewed
	// local clock neither expires it early nor stretches it. Offline is set by the daemon when Paperboat could not be
	// reached for a descriptor: the stream carries no credential and the host admits it from its own signed scopes.
	Offline bool `json:"offline,omitempty"`
	// Resume re-attaches a terminal this daemon held with the attachment's resume secret, which the daemon keeps per
	// input owner: no credential, no server grant. The daemon answers resume_unavailable when it holds none.
	Resume bool `json:"resume,omitempty"`
}

type PeerTerminalPayload struct {
	Scopes              []string          `json:"scopes,omitempty"`
	Protocol            string            `json:"protocol"`
	Debug               bool              `json:"debug,omitempty"`
	SessionID           string            `json:"session_id,omitempty"`
	SessionName         string            `json:"session_name,omitempty"`
	CWD                 string            `json:"cwd,omitempty"`
	Environment         map[string]string `json:"environment,omitempty"`
	Columns             uint16            `json:"columns,omitempty"`
	Rows                uint16            `json:"rows,omitempty"`
	RestartIfNotRunning bool              `json:"restart_if_not_running,omitempty"`
	Record              bool              `json:"record,omitempty"`
	ReplayHistory       bool              `json:"replay_history,omitempty"`
	AfterSequence       int               `json:"after_sequence,omitempty"`
	InputAttachmentID   string            `json:"input_attachment_id,omitempty"`
	// InputOwner identifies one pb connect across redials so the daemon keeps its unanswered input.
	InputOwner string `json:"input_owner,omitempty"`
	// LoginUser is the OS user an ssh stream logs in as; see resolver.TerminalTarget.LoginUser.
	LoginUser string `json:"login_user,omitempty"`
}

// InspectorRequest is one explicit inspector call. The daemon owns the CLI-role peer identity,
// so the CLI process sends the call here instead of opening a second native session on it.
type InspectorRequest struct {
	Access api.InspectorAccess `json:"access"`
	Grant  string              `json:"grant"`
	Method string              `json:"method"`
	Path   string              `json:"path"`
	Query  string              `json:"query,omitempty"`
	Body   []byte              `json:"body,omitempty"`
}

// InspectorResult is the inspector endpoint's HTTP status and body.
type InspectorResult struct {
	Status  int    `json:"status"`
	Payload []byte `json:"payload"`
}

type PeerProbeResult struct {
	Path           string `json:"path"`
	RTTNanoseconds int64  `json:"rtt_nanoseconds"`
}

const RelayInventorySchemaV1 = "paperboat.relay-inventory/v1"

// WorkerOpenSSHTimeout is how long the daemon waits for one answer of the hostd worker.
const (
	WorkerOpenSSHTimeout = 5 * time.Second
)

// OpenConnectionsSchemaV1 versions the answer to GET /v1/connections.
const OpenConnectionsSchemaV1 = "paperboat.open-connections/v1"

// OpenConnections is what the daemon carries from this computer right now. An update restarts the daemon and ends
// these, so a manual one asks first. Connections to this computer go on through an update and are not counted.
type OpenConnections struct {
	Schema   string `json:"schema"`
	SSH      int    `json:"ssh"`
	Forwards int    `json:"forwards"`
}

type RelayCandidate struct {
	NodeID     string   `json:"node_id"`
	Region     string   `json:"region"`
	State      string   `json:"state"`
	ObservedAt int64    `json:"observed_at"`
	ExpiresAt  int64    `json:"expires_at"`
	Roles      []string `json:"roles"`
	Transports []string `json:"transports"`
	// RTTMillis and ProbedAt are this machine's own latest connect time to the relay and when it was measured
	// (netlatency.Watcher); absent while the relay has not answered a probe.
	RTTMillis int64 `json:"rtt_ms,omitempty"`
	ProbedAt  int64 `json:"probed_at,omitempty"`
	// Unmeasured: this machine measures another relay of the region, so having no time says nothing about this one.
	Unmeasured bool `json:"unmeasured,omitempty"`
}

type RelayInventory struct {
	Schema     string           `json:"schema"`
	Candidates []RelayCandidate `json:"candidates"`
}

func (v RelayInventory) Validate() error {
	if v.Schema != RelayInventorySchemaV1 || len(v.Candidates) > 32 {
		return ErrInvalidConfig
	}
	for _, candidate := range v.Candidates {
		if !safeValue(candidate.NodeID) || !safeValue(candidate.Region) || !oneOf(candidate.State, "ready", "draining", "unavailable") || candidate.ObservedAt <= 0 || candidate.ExpiresAt <= candidate.ObservedAt || candidate.RTTMillis < 0 || candidate.RTTMillis > 60_000 || candidate.ProbedAt < 0 || len(candidate.Roles) > 8 || len(candidate.Transports) > 8 {
			return ErrInvalidConfig
		}
	}
	return nil
}

func validNativeProbePath(path string) bool {
	return oneOf(path, "direct", "regional_relay", "unknown")
}

func NewPeerStreamRequest(machineID, environmentID string, machineGeneration uint64, consumer, operationID, credential string, deadline time.Time, maximumBytes uint64, payload json.RawMessage) (PeerStreamRequest, error) {
	value := PeerStreamRequest{Workspace: "personal", Schema: PeerStreamSchemaV1, MachineID: machineID, EnvironmentID: environmentID, MachineGeneration: machineGeneration, Consumer: consumer, OperationID: operationID, Credential: credential, Deadline: deadline.UTC(), MaximumBytes: maximumBytes, Payload: append(json.RawMessage(nil), payload...)}
	if value.Validate(serverclock.Now().UTC()) != nil {
		return PeerStreamRequest{}, ErrInvalidConfig
	}
	return value, nil
}

func NewPendingPeerStreamRequest(machineID, environmentID string, machineGeneration uint64, consumer, operationID string, deadline time.Time, maximumBytes uint64, payload json.RawMessage) (PeerStreamRequest, error) {
	value := PeerStreamRequest{Workspace: "personal", Schema: PeerStreamSchemaV1, MachineID: machineID, EnvironmentID: environmentID, MachineGeneration: machineGeneration, Consumer: consumer, OperationID: operationID, Deadline: deadline.UTC(), MaximumBytes: maximumBytes, Payload: append(json.RawMessage(nil), payload...)}
	if value.ValidatePending(serverclock.Now().UTC()) != nil {
		return PeerStreamRequest{}, ErrInvalidConfig
	}
	return value, nil
}

func (r PeerStreamRequest) Validate(now time.Time) error {
	if r.Workspace != "" && api.ValidateWorkspaceSelector(r.Workspace) != nil {
		return ErrInvalidConfig
	}
	if r.UsageSessionID != "" && (r.Consumer != "config_compare" || !safeValue(r.UsageSessionID)) {
		return ErrInvalidConfig
	}
	if r.Schema != PeerStreamSchemaV1 || !safeValue(r.MachineID) || !safeValue(r.EnvironmentID) || r.MachineGeneration == 0 || !peerconsumer.Daemon(r.Consumer) || !safeValue(r.OperationID) || (r.Credential == "") != (r.Offline || r.Resume) || r.Offline && !peerconsumer.Offline(r.Consumer) || r.Resume && (r.Offline || r.Consumer != "terminal") || len(r.Credential) > 16<<10 || r.Deadline.IsZero() || r.Deadline.Sub(now) > 24*time.Hour || r.MaximumBytes == 0 || len(r.Payload) > 64<<10 || len(r.Payload) > 0 && !json.Valid(r.Payload) {
		return ErrInvalidConfig
	}
	if !r.Deadline.After(now) {
		return CredentialExpiredError{ExpiresAt: r.Deadline}
	}
	return nil
}

// ValidatePending permits the daemon to fill the short-lived operation
// credential immediately before opening the peer stream. Pending requests are
// accepted only by the daemon broker; they are never sent to a peer.
func (r PeerStreamRequest) ValidatePending(now time.Time) error {
	if api.ValidateWorkspaceSelector(r.Workspace) != nil {
		return ErrInvalidConfig
	}
	if r.Credential != "" || r.Resume || r.Offline { // an offline request is complete: the host admits it from its own rules
		return r.Validate(now)
	}
	if r.Schema != PeerStreamSchemaV1 || !safeValue(r.MachineID) || !safeValue(r.EnvironmentID) || r.MachineGeneration == 0 || !peerconsumer.Pending(r.Consumer) || !safeValue(r.OperationID) || r.Deadline.IsZero() || r.Deadline.Sub(now) > 24*time.Hour || r.MaximumBytes == 0 || len(r.Payload) > 64<<10 || len(r.Payload) > 0 && !json.Valid(r.Payload) {
		return ErrInvalidConfig
	}
	return nil
}

type CompletionItem struct {
	Kind          string `json:"kind"`
	Value         string `json:"value"`
	Description   string `json:"description"`
	EnvironmentID string `json:"environment_id,omitempty"`
}

type CompletionSnapshot struct {
	Schema     string           `json:"schema"`
	ObservedAt time.Time        `json:"observed_at"`
	Items      []CompletionItem `json:"items"`
}

func (s CompletionSnapshot) Validate() error {
	if s.Schema != CompletionSchemaV1 || s.ObservedAt.IsZero() || len(s.Items) > 20_000 {
		return ErrInvalidResponse
	}
	for _, item := range s.Items {
		if !oneOf(item.Kind, "machine", "tunnel", "session", "transfer_target", "transfer_tag") || !safeCompletionValue(item.Value) || !safeText(item.Description) || item.EnvironmentID != "" && !safeValue(item.EnvironmentID) {
			return ErrInvalidResponse
		}
	}
	return nil
}

func safeCompletionValue(value string) bool {
	return value != "" && len(value) <= 128 && !strings.ContainsAny(value, "\x00\t\r\n")
}

var (
	ErrInvalidConfig      = errors.New("invalid local API configuration")
	ErrAlreadyRunning     = errors.New("local API is already running")
	ErrUnsafeSocket       = errors.New("local API socket is unsafe")
	ErrPermission         = errors.New("local API peer is not authorized")
	ErrVersionMismatch    = errors.New("local API version mismatch")
	ErrInvalidResponse    = errors.New("invalid local API response")
	ErrStaleObservation   = errors.New("local transport observation is stale")
	ErrObservationLimit   = errors.New("local transport observation limit reached")
	ErrExecStartUncertain = errors.New("remote execution start outcome is uncertain")
)

type Peer struct {
	UID int `json:"uid"`
	GID int `json:"gid"`
	PID int `json:"pid"`
	// SID is set only for Windows named-pipe peers. Windows authorization never
	// relies on the Unix UID/GID fields.
	SID string `json:"sid,omitempty"`
	// Admin is set for a Windows peer whose token is an elevated member of Administrators.
	Admin bool `json:"admin,omitempty"`
}

// NoPathCode is a machine's health item while this computer recently failed to reach it on any path.
const NoPathCode = "no_path"

type HealthItem struct {
	Code        string     `json:"code"`
	Severity    string     `json:"severity"`
	Title       string     `json:"title"`
	BrokenSince *time.Time `json:"broken_since,omitempty"`
	Recovery    string     `json:"recovery"`
	ETag        string     `json:"etag"`
}

type MachineStatus struct {
	ID            string `json:"id"`
	EnvironmentID string `json:"environment_id,omitempty"`
	WorkspaceRoot string `json:"workspace_root,omitempty"`
	Alias         string `json:"alias"`
	// Ownership and OwnerAccount let a CLI resolve a personal-workspace target from this
	// snapshot without listing the account's machines again.
	Ownership    string `json:"ownership,omitempty"`
	OwnerAccount string `json:"owner_account,omitempty"`
	OwnerTeamID  string `json:"owner_team_id,omitempty"`
	// Tags are the machine's tags in the account's policy (tag:<name>), for pb status.
	Tags     []string `json:"tags,omitempty"`
	Platform string   `json:"platform,omitempty"`
	Eligible bool     `json:"eligible"`
	// State to EnvironmentInjection are what the machine lists and Home show and offer beside the rest of this entry.
	// They decide no access. Permissions is null when the server names none, which is not "nothing allowed".
	State                string   `json:"state,omitempty"`
	Permissions          []string `json:"permissions"`
	CanManage            bool     `json:"can_manage,omitempty"`
	CanMaintain          bool     `json:"can_maintain,omitempty"`
	AvailabilityMode     string   `json:"availability_mode,omitempty"`
	TerminalReadiness    string   `json:"terminal_readiness,omitempty"`
	EnvironmentInjection bool     `json:"environment_injection,omitempty"`

	RuntimeState   string     `json:"runtime_state"`
	Generation     uint64     `json:"generation"`
	LastObservedAt *time.Time `json:"last_observed_at,omitempty"`
	// LastReachedAt and LastFailedAt are when this computer last connected to the machine, and last failed to (the
	// daemon's passive record; no probing).
	LastReachedAt   *time.Time `json:"last_reached_at,omitempty"`
	LastFailedAt    *time.Time `json:"last_failed_at,omitempty"`
	ActiveConsumers uint64     `json:"active_consumers"`
	SelectedPath    string     `json:"selected_path"`
	// TransportConsumers reports every active path for this machine. The
	// selected_path scalar remains for single-path callers and is "mixed" when
	// more than one path has consumers.
	TransportConsumers []TransportConsumer `json:"transport_consumers,omitempty"`
	StandbyPath        string              `json:"standby_path,omitempty"`
	RelayRegion        string              `json:"relay_region,omitempty"`
	TransferReadiness  string              `json:"transfer_readiness"`
	LeaseReadiness     string              `json:"tunnel_readiness"`
	SSHReadiness       string              `json:"ssh_readiness"`
	// SSHUser and SSHPort are the machine's managed SSH target (its setup user and sshd port) when listed.
	SSHUser string `json:"ssh_user,omitempty"`
	SSHPort uint16 `json:"ssh_port,omitempty"`
	// SSHHostKeys is the machine's active SSH host key set, for the CLI's known_hosts helper.
	SSHHostKeys     []string     `json:"ssh_host_keys,omitempty"`
	NATMappingIPv4  string       `json:"nat_mapping_ipv4"`
	NATMappingIPv6  string       `json:"nat_mapping_ipv6"`
	CaptivePortal   string       `json:"captive_portal"`
	PMTU            string       `json:"pmtu"`
	RouterProtocol  string       `json:"router_protocol"`
	RouterMapping   string       `json:"router_mapping"`
	MappingLifetime string       `json:"mapping_lifetime"`
	UpdateHealth    string       `json:"update_health"`
	Health          []HealthItem `json:"health"`
}

// TransportConsumer is one active path and the number of local consumers
// currently using it. It intentionally does not identify terminal sessions.
// The local status endpoint is machine-scoped and must not expose session
// metadata from other clients.
type TransportConsumer struct {
	Path            string `json:"path"`
	ActiveConsumers uint64 `json:"active_consumers"`
	RelayRegion     string `json:"relay_region,omitempty"`
}

// OfflineOnly reports a daemon whose only health item is that the Paperboat server is down or in maintenance, or that this
// computer's network is down: an update commits on it and the machine reconnects later.
func (s Snapshot) OfflineOnly() bool {
	return len(s.Health) == 1 && oneOf(s.Health[0].Code, "control_plane_unavailable", maintenance.Code, "network_down")
}

type Snapshot struct {
	Schema        string          `json:"schema"`
	Generation    uint64          `json:"generation"`
	ObservedAt    time.Time       `json:"observed_at"`
	DaemonState   string          `json:"daemon_state"`
	DaemonVersion string          `json:"daemon_version"`
	Health        []HealthItem    `json:"health"`
	Machines      []MachineStatus `json:"machines"`
	// SSHDomain is the canonical ending of the managed OpenSSH configuration (<alias>.<domain>), once it is installed, and
	// SSHEndings every ending it answers, the one to show first. Read them with SSHNames.
	SSHDomain  string   `json:"ssh_domain,omitempty"`
	SSHEndings []string `json:"ssh_endings,omitempty"`
	// MachineDomains are the domains machine names work under on this computer, the one to show first at the front.
	MachineDomains []sshnames.Domain `json:"machine_domains,omitempty"`
	// HomeRelay is the relay this machine advertises as its home to its peers: its own lowest latency reachable relay,
	// from its periodic probes (each machine's relay path is RelayRegion). Absent while no relay is usable.
	HomeRelay *HomeRelay `json:"home_relay,omitempty"`
	// Account is the signed-in account as the daemon read it with its machine list, for the menu bar app, which asks
	// the server nothing itself. Absent on a computer without the app, while signed out, and before the first read.
	Account *AccountStatus `json:"account,omitempty"`
}

// AccountStatus is the account's name and address, its console and every workspace it belongs to.
type AccountStatus struct {
	// Email is absent while the account hides it, or before that is known.
	Email       string            `json:"email,omitempty"`
	DisplayName string            `json:"display_name,omitempty"`
	ConsoleURL  string            `json:"console_url,omitempty"`
	Workspaces  []WorkspaceStatus `json:"workspaces"`
	// ExitNodes are the machines this account may use as exit node now, in any workspace.
	ExitNodes []ExitNode `json:"exit_nodes,omitempty"`
}

// ExitNode is a machine offered as an exit node that the policy lets this account use.
type ExitNode struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Online bool   `json:"online"`
	// Workspaces are the ones that offer it, "personal" or a team.
	Workspaces []string `json:"workspaces"`
}

func (n ExitNode) valid() bool {
	return safeValue(n.ID) && safeText(n.Name) && len(n.Workspaces) <= maxWorkspaces && !slices.ContainsFunc(n.Workspaces, func(id string) bool { return !safeValue(id) })
}

// WorkspaceStatus is one workspace (personal or a team) as `pb switch` names it, its machines under their names
// there (id: name) and the Team Inbox requests waiting for this account in it.
type WorkspaceStatus struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	Kind     string            `json:"kind"`
	Machines map[string]string `json:"machines"`
	Inbox    int               `json:"inbox"`
	// NeedsSignIn: the team wants a company sign-in the account does not have.
	NeedsSignIn bool `json:"needs_sign_in,omitempty"`
	// SignedInUntil is when the one it has runs out.
	SignedInUntil *time.Time `json:"signed_in_until,omitempty"`
}

// maxWorkspaces bounds an account's workspaces in a snapshot.
const maxWorkspaces = 64

func (a AccountStatus) validate() bool {
	if a.Email != "" && !safeText(a.Email) || a.DisplayName != "" && !safeText(a.DisplayName) || a.ConsoleURL != "" && !validConsoleURL(a.ConsoleURL) || len(a.Workspaces) > maxWorkspaces || len(a.ExitNodes) > maxMachines {
		return false
	}
	for _, node := range a.ExitNodes {
		if !node.valid() {
			return false
		}
	}
	for _, workspace := range a.Workspaces {
		if !safeValue(workspace.ID) || !safeText(workspace.Name) || !safeValue(workspace.Kind) || len(workspace.Machines) > maxMachines || workspace.Inbox < 0 {
			return false
		}
		for id, name := range workspace.Machines {
			if !safeValue(id) || !safeText(name) {
				return false
			}
		}
	}
	return true
}

// Sanitized is a copy the snapshot accepts: at most maxWorkspaces workspaces and none of the entries validate refuses
// (a name the menu cannot show is left out), so menu-only data never makes the whole snapshot invalid.
func (a AccountStatus) Sanitized() AccountStatus {
	out := AccountStatus{Email: a.Email, DisplayName: a.DisplayName, ConsoleURL: a.ConsoleURL, Workspaces: []WorkspaceStatus{}}
	if out.Email != "" && !safeText(out.Email) {
		out.Email = ""
	}
	if out.DisplayName != "" && !safeText(out.DisplayName) {
		out.DisplayName = ""
	}
	if out.ConsoleURL != "" && !validConsoleURL(out.ConsoleURL) {
		out.ConsoleURL = ""
	}
	for _, node := range a.ExitNodes {
		if len(out.ExitNodes) < maxMachines && node.valid() {
			out.ExitNodes = append(out.ExitNodes, node)
		}
	}
	for _, workspace := range a.Workspaces {
		if len(out.Workspaces) == maxWorkspaces {
			break
		}
		if !safeValue(workspace.ID) || !safeText(workspace.Name) || !safeValue(workspace.Kind) || workspace.Inbox < 0 {
			continue
		}
		machines := make(map[string]string, min(len(workspace.Machines), maxMachines))
		for id, name := range workspace.Machines {
			if len(machines) < maxMachines && safeValue(id) && safeText(name) {
				machines[id] = name
			}
		}
		workspace.Machines = machines
		out.Workspaces = append(out.Workspaces, workspace)
	}
	return out
}

// validConsoleURL: an absolute http(s) address the menu may open.
func validConsoleURL(value string) bool {
	parsed, err := url.Parse(value)
	return err == nil && safeText(value) && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

// HomeRelay names the home relay by its node id (the label, a region, can be shared by several relays).
type HomeRelay struct {
	NodeID string `json:"node_id"`
	Region string `json:"region,omitempty"`
}

type StatusEvent struct {
	Schema   string   `json:"schema"`
	Snapshot Snapshot `json:"snapshot"`
}

type TransportObservation struct {
	Schema             string              `json:"schema"`
	SourceID           string              `json:"source_id"`
	Sequence           uint64              `json:"sequence"`
	ObservedAt         time.Time           `json:"observed_at"`
	ExpiresAt          time.Time           `json:"expires_at"`
	MachineID          string              `json:"machine_id"`
	ActiveConsumers    uint64              `json:"active_consumers"`
	SelectedPath       string              `json:"selected_path"`
	TransportConsumers []TransportConsumer `json:"transport_consumers,omitempty"`
	StandbyPath        string              `json:"standby_path,omitempty"`
	RelayRegion        string              `json:"relay_region,omitempty"`
	NATMappingIPv4     string              `json:"nat_mapping_ipv4"`
	NATMappingIPv6     string              `json:"nat_mapping_ipv6"`
	CaptivePortal      string              `json:"captive_portal"`
	PMTU               string              `json:"pmtu"`
	RouterProtocol     string              `json:"router_protocol"`
	RouterMapping      string              `json:"router_mapping"`
	MappingLifetime    string              `json:"mapping_lifetime"`
}

func (o TransportObservation) Validate() error {
	if o.Schema != ObservationSchemaV1 || !safeValue(o.SourceID) || o.Sequence == 0 || o.ObservedAt.IsZero() || o.ExpiresAt.IsZero() || !o.ExpiresAt.After(o.ObservedAt) || o.ExpiresAt.Sub(o.ObservedAt) > 30*time.Second || !safeValue(o.MachineID) || o.ActiveConsumers > 1024 || !transportSummary(o.SelectedPath, o.ActiveConsumers, o.TransportConsumers, o.StandbyPath, o.RelayRegion) || !natMapping(o.NATMappingIPv4) || !natMapping(o.NATMappingIPv6) || !captivePortal(o.CaptivePortal) || !pmtu(o.PMTU) || !routerProtocol(o.RouterProtocol) || !routerMapping(o.RouterMapping) || !mappingLifetime(o.MappingLifetime) {
		return ErrInvalidResponse
	}
	return nil
}

// SSHNames are the endings a machine's SSH name works under on this computer, the zero value before managed SSH is installed.
func (s Snapshot) SSHNames() sshnames.Endings {
	names, err := sshnames.New(s.SSHDomain, s.SSHEndings)
	if err != nil {
		return sshnames.Endings{}
	}
	return names.WithDomains(s.MachineDomains)
}

func (s Snapshot) Validate() error {
	if s.Schema != SnapshotSchemaV1 || s.Generation == 0 || s.ObservedAt.IsZero() || !oneOf(s.DaemonState, "starting", "ready", "degraded", "draining", "stopping", "awaiting_enrollment") || !safeValue(s.DaemonVersion) || len(s.Machines) > maxMachines {
		return ErrInvalidResponse
	}
	for _, item := range s.Health {
		if !validHealth(item) {
			return ErrInvalidResponse
		}
	}
	if s.HomeRelay != nil && (!safeValue(s.HomeRelay.NodeID) || s.HomeRelay.Region != "" && !safeValue(s.HomeRelay.Region)) {
		return ErrInvalidResponse
	}
	if s.Account != nil && !s.Account.validate() {
		return ErrInvalidResponse
	}
	seen := make(map[string]bool, len(s.Machines))
	for _, machine := range s.Machines {
		if seen[machine.ID] || machine.Validate() != nil {
			return ErrInvalidResponse
		}
		seen[machine.ID] = true
	}
	return nil
}

// Validate checks the machine portion of a snapshot independently from its
// daemon-owned envelope. Consumers of derived contracts can validate the
// machine without manufacturing an authenticated Snapshot.
func (m MachineStatus) Validate() error {
	if !safeValue(m.ID) || !safeText(m.Alias) || !oneOf(m.RuntimeState, "starting", "ready", "degraded", "offline", "stopped", "failed") || !transportSummary(m.SelectedPath, m.ActiveConsumers, m.TransportConsumers, m.StandbyPath, m.RelayRegion) || !readiness(m.TransferReadiness) || !readiness(m.LeaseReadiness) || !readiness(m.SSHReadiness) || !natMapping(m.NATMappingIPv4) || !natMapping(m.NATMappingIPv6) || !captivePortal(m.CaptivePortal) || !pmtu(m.PMTU) || !routerProtocol(m.RouterProtocol) || !routerMapping(m.RouterMapping) || !mappingLifetime(m.MappingLifetime) || !oneOf(m.UpdateHealth, "unknown", "healthy", "recovery_required") {
		return ErrInvalidResponse
	}
	for _, item := range m.Health {
		if !validHealth(item) {
			return ErrInvalidResponse
		}
	}
	return nil
}

func optionalTransportPath(value string) bool {
	return value == "" || oneOf(value, "none", "direct", "relay", "wss")
}

func transportSummary(selected string, total uint64, consumers []TransportConsumer, standby, relayRegion string) bool {
	if !oneOf(selected, "none", "direct", "relay", "wss", "mixed") || !optionalTransportPath(standby) || total == 0 && standby != "" && standby != "none" || standby != "" && standby != "none" && standby == selected || selected != "relay" && selected != "wss" && relayRegion != "" || relayRegion != "" && !safeValue(relayRegion) {
		return false
	}
	if len(consumers) == 0 {
		return selected != "mixed" && !(total > 0 && selected == "none")
	}
	if len(consumers) > 3 || standby != "" && standby != "none" {
		return false
	}
	seen := make(map[string]struct{}, len(consumers))
	var counted uint64
	for _, consumer := range consumers {
		if !oneOf(consumer.Path, "direct", "relay", "wss") || consumer.ActiveConsumers == 0 || ^uint64(0)-counted < consumer.ActiveConsumers || consumer.RelayRegion != "" && (!oneOf(consumer.Path, "relay", "wss") || !safeValue(consumer.RelayRegion)) {
			return false
		}
		if _, exists := seen[consumer.Path]; exists {
			return false
		}
		seen[consumer.Path] = struct{}{}
		counted += consumer.ActiveConsumers
	}
	if counted != total {
		return false
	}
	if len(consumers) == 1 {
		return selected == consumers[0].Path && relayRegion == consumers[0].RelayRegion
	}
	return selected == "mixed" && relayRegion == ""
}

func validHealth(item HealthItem) bool {
	return safeValue(item.Code) &&
		oneOf(item.Severity, "info", "warning", "error") &&
		safeText(item.Title) &&
		safeText(item.Recovery) &&
		safeValue(item.ETag)
}

func readiness(value string) bool { return oneOf(value, "ready", "degraded", "unavailable") }
func natMapping(value string) bool {
	return oneOf(value, "unknown", "endpoint_independent", "destination_dependent")
}
func captivePortal(value string) bool { return oneOf(value, "unknown", "clear", "suspected") }
func pmtu(value string) bool {
	return oneOf(value, "unknown", "below_quic_floor", "minimum_1200", "standard", "extended")
}

func routerMapping(value string) bool {
	return oneOf(value, "unknown", "unavailable", "verified", "untrusted", "unreachable")
}

func routerProtocol(value string) bool {
	return oneOf(value, "unknown", "none", "pcp", "nat_pmp", "upnp")
}

func mappingLifetime(value string) bool {
	return oneOf(value, "unknown", "under_30s", "30s_to_2m", "2m_to_10m", "over_10m")
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

// ValidRelayRegion reports whether a relay region may appear in a snapshot.
func ValidRelayRegion(value string) bool { return safeValue(value) }

func safeValue(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("_.:-", character)) {
			return false
		}
	}
	return true
}

func safeText(value string) bool {
	return value != "" && len(value) <= maximumText && !strings.ContainsAny(value, "\x00\r\n")
}

// LocalBusy is the answer to GET /v1/local/busy on the work socket: paperboatd's updater waits while it is busy.
type LocalBusy struct {
	Busy   bool   `json:"busy"`
	Reason string `json:"reason"`
}

// The reasons LocalBusy names.
const (
	BusySSHStream    = "ssh stream"
	BusyForward      = "forward"
	BusyFileTransfer = "file transfer"
)

// recipeEnrollAnswerSlack: paperboatd's call waits this much past adminapi.RecipeEnrollLimit (the host child's bound)
// so the host child's own answer arrives first; the admin operation that binds a recipe waits longer still.
const recipeEnrollAnswerSlack = 30 * time.Second

// RecipeEnrollRequest is POST /v1/local/recipe/enroll: paperboatd, as root, hands
// the host child the recipe session it started from the token and root's recipe key, which the host child stores as
// is. One JSON, recipeenv's: {session:{access_token, refresh_token, token_type, expires_in, cli_client_session_id,
// scope}, recipe_key:{token_id, recipe_private_key, machine_private_key}}. It carries a session and private keys:
// never log it.
type RecipeEnrollRequest = recipeenv.EnrollRequest

// RecipeEnrollResult is the host child's answer {machine_id, identity_public_key, token_id, machine_public_key};
// machine_public_key is the base64 public half of the machine key it stored, which root compares with its own.
type RecipeEnrollResult = recipeenv.Enrollment

// validRecipeEnrollRequest bounds what the host child accepts: a whole Bearer session of at most a day and a key file
// recipekey.Parse would accept (a token id, 32-byte private and machine keys).
func validRecipeEnrollRequest(r RecipeEnrollRequest) bool {
	s, k := r.Session, r.RecipeKey
	return s.AccessToken != "" && s.RefreshToken != "" && s.CLIClientSessionID != "" && s.TokenType == "Bearer" && s.ExpiresIn > 0 && s.ExpiresIn <= 86400 &&
		recipe.ValidID(k.TokenID) && len(k.PrivateKey) == hybridkem.PrivateKeySize && len(k.Machine) == hybridkem.PrivateKeySize && (r.Name == "" || recipeenv.ValidName(r.Name))
}

// validRecipeEnrollResult reports a complete answer.
func validRecipeEnrollResult(r RecipeEnrollResult) bool {
	public, err := base64.StdEncoding.DecodeString(r.MachinePublicKey)
	return safeValue(r.MachineID) && r.IdentityPublicKey != "" && len(r.IdentityPublicKey) <= 4096 && safeValue(r.TokenID) && err == nil && len(public) == hybridkem.PublicKeySize
}
