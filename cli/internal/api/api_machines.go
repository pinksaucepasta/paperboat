package api

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/machinename"
)

type Pagination struct {
	Limit      int  `json:"limit"`
	Offset     int  `json:"offset"`
	Total      int  `json:"total"`
	NextOffset *int `json:"next_offset"`
}

// UserMachine describes an enrolled machine. The control plane owns its lifecycle
// and authorization; the CLI uses this metadata to select and manage it.
type UserMachine struct {
	Ownership    string `json:"ownership"`
	OwnerAccount string `json:"owner_account,omitempty"`
	OwnerTeamID  string `json:"owner_team_id,omitempty"`
	// RecordingTeamID is set only for the caller's own personal machine shared into a team: whose key it records with.
	RecordingTeamID string   `json:"recording_team_id,omitempty"`
	Permissions     []string `json:"permissions"`
	// Reach is set when only a rule for ports, services or the exit node lets the account see the machine: its details
	// are empty then.
	Reach *MachineReach `json:"reach,omitempty"`
	// Tags are the machine's tags in the selected workspace's policy (tag:<name>).
	Tags      []string `json:"tags,omitempty"`
	CanManage bool     `json:"can_manage"`
	// ExitNodeOffered: a manager offers the machine as an exit node, in the asked workspace or else in ExitWorkspaces.
	ExitNodeOffered bool       `json:"exit_node_offered"`
	ExitWorkspaces  []string   `json:"exit_workspaces"`
	Shared          bool       `json:"shared"`
	ID              string     `json:"id"`
	EnvironmentID   string     `json:"environment_id"`
	Alias           string     `json:"alias"`
	State           string     `json:"state"`
	SeatState       string     `json:"seat_state"`
	Online          bool       `json:"online"`
	LastSeenAt      *time.Time `json:"last_seen_at,omitempty"`
	Platform        string     `json:"platform"`
	Architecture    string     `json:"architecture"`
	WorkspaceRoot   string     `json:"workspace_root"`
	// DeviceType is the effective type (shared/devicetype id, "" unknown); DeviceTypeDetected is what the
	// machine reported; DeviceTypeOverride is the user's choice, nil for Automatic.
	DeviceType         string  `json:"device_type"`
	DeviceTypeDetected string  `json:"device_type_detected"`
	DeviceTypeOverride *string `json:"device_type_override"`

	Capabilities           MachineCapabilities `json:"capabilities"`
	PublicIdentityKey      string              `json:"public_identity_key"`
	AssignedIP             string              `json:"assigned_ip,omitempty"`
	NetworkApproved        bool                `json:"network_approved"`
	InstallationGeneration int64               `json:"installation_generation"`
	Availability           AvailabilityPolicy  `json:"availability"`
	RuntimeDiagnostics     RuntimeDiagnostics  `json:"runtime_diagnostics"`
	Installation           *ClientInstallation `json:"installation,omitempty"`
	// SSH is the machine's managed SSH target for its current installation, listed only when
	// the caller may use managed SSH there.
	SSH           *MachineSSH  `json:"ssh,omitempty"`
	SSHAuthority  SSHAuthority `json:"-"`
	SSHLocalReady bool         `json:"-"`
	SSHLocalCode  string       `json:"-"`
	SSHUser       string       `json:"-"`
	SSHPort       uint16       `json:"-"`
	SSHHostKeys   []string     `json:"-"`
	// Phone is set on a machine running the Paperboat app, and only there.
	Phone *Phone `json:"app,omitempty"`
}

// Phone is what a phone says it runs on and what waits for it on the account's machines.
type Phone struct {
	Model        string   `json:"model,omitempty"`
	OSVersion    string   `json:"os_version,omitempty"`
	AppVersion   string   `json:"app_version,omitempty"`
	WaitingFiles int      `json:"waiting_files"`
	WaitingOn    []string `json:"waiting_on"`
	// Waiting is each send that waits for it, oldest first.
	Waiting []WaitingDelivery `json:"waiting"`
}

// ExitOfferedIn reports whether the machine is offered as an exit node in workspace, in a machine read with or without one.
func (m UserMachine) ExitOfferedIn(workspace string) bool {
	return m.ExitNodeOffered && (len(m.ExitWorkspaces) == 0 || slices.Contains(m.ExitWorkspaces, workspace))
}

// MachineReach is what an account that does not see a machine's details may use on it.
type MachineReach struct {
	Ports    string   `json:"ports"` // "22,8000-8100"
	ExitNode bool     `json:"exit_node"`
	Services []string `json:"services"`
}

// String is "ports 22,8000-8100, services nas, exit node".
func (r MachineReach) String() string {
	var parts []string
	if r.Ports != "" {
		parts = append(parts, "ports "+r.Ports)
	}
	if len(r.Services) > 0 {
		parts = append(parts, "services "+strings.Join(r.Services, " "))
	}
	if r.ExitNode {
		parts = append(parts, "exit node")
	}
	return cmp.Or(strings.Join(parts, ", "), "recordings")
}

// MachineSSH is the managed SSH target an inventory item carries; HostKeyGeneration is 0 until
// the machine has active host keys for that installation.
type MachineSSH struct {
	OSUser            string `json:"os_user"`
	Port              uint16 `json:"port"`
	TargetGeneration  uint64 `json:"target_generation"`
	HostKeyGeneration uint64 `json:"host_key_generation"`
	// HostKeys is the active host key set (public keys), so known_hosts needs no request per connection.
	HostKeys []string `json:"host_keys,omitempty"`
	// HostKeyConflict is set while the machine's host keys are also another live machine's (a cloned image).
	HostKeyConflict *HostKeyConflict `json:"host_key_conflict,omitempty"`
	// Unreachable is set while the machine reports that its SSH server does not answer.
	Unreachable bool `json:"unreachable,omitempty"`
}

// HostKeyConflict names the machine that already has the keys, when the caller may see it.
type HostKeyConflict struct {
	MachineName string `json:"machine_name,omitempty"`
}

// PolicyOff reports that the policy gives the viewer no action (terminal, files, managed_ssh...) on this machine
// (a deny turns it off for the owner too). A listing without permissions says nothing.
func (m UserMachine) PolicyOff(action string) bool {
	return m.Permissions != nil && !slices.Contains(m.Permissions, action)
}

// CurrentSSH returns the listed SSH target when it is complete and belongs to the machine's
// current installation.
func (m UserMachine) CurrentSSH() (MachineSSH, bool) {
	if m.SSH == nil || m.SSH.OSUser == "" || m.SSH.Port == 0 || m.InstallationGeneration < 1 || m.SSH.TargetGeneration != uint64(m.InstallationGeneration) {
		return MachineSSH{}, false
	}
	if m.SSH.HostKeyGeneration != 0 && m.SSH.HostKeyGeneration != m.SSH.TargetGeneration {
		return MachineSSH{}, false
	}
	return *m.SSH, true
}

type SSHAuthority struct {
	TargetGeneration  uint64
	HostKeyGeneration uint64
	// HostKeyInUse: the machine shares its host keys with HostKeyInUseBy (empty when not visible); a warning only.
	HostKeyInUse   bool
	Unreachable    bool // the machine reports that its SSH server does not answer
	HostKeyInUseBy string
}

type ManagedSSHTarget struct {
	Type                  string `json:"type"`
	Version               int    `json:"version"`
	MachineID             string `json:"machine_id"`
	MachineGeneration     uint64 `json:"machine_generation"`
	OSUser                string `json:"os_user"`
	Port                  uint16 `json:"port"`
	ReconciliationVersion uint64 `json:"reconciliation_version"`
}

type ManagedSSHHostKeySet struct {
	Type                  string   `json:"type"`
	Version               int      `json:"version"`
	SetID                 string   `json:"set_id"`
	MachineID             string   `json:"machine_id"`
	MachineGeneration     uint64   `json:"machine_generation"`
	ObservationGeneration uint64   `json:"observation_generation"`
	Keys                  []string `json:"keys"`
	Fingerprint           string   `json:"fingerprint"`
	State                 string   `json:"state"`
	ReconciliationVersion uint64   `json:"reconciliation_version"`
}

// ManagedSSHUserCAs is the server-signed set of user CA keys, principal and revoked key IDs a machine trusts for
// managed SSH logins (shared/managedssh CASetClaims). The host verifies it (auth.VerifiedCASet) before using any of it.
type ManagedSSHUserCAs struct {
	Signed string `json:"signed"`
}

// ManagedSSHCertificate is a short-lived user certificate for one machine.
type ManagedSSHCertificate struct {
	Type              string `json:"type"`
	Version           int    `json:"version"`
	MachineID         string `json:"machine_id"`
	MachineGeneration uint64 `json:"machine_generation"`
	OSUser            string `json:"os_user"`
	Certificate       string `json:"certificate"`
	ValidBefore       string `json:"valid_before"`
}

type ClientInstallation struct {
	ControlURL          string `json:"control_url"`
	HelperListenAddress string `json:"helper_listen_address"`
}

type MachineCapability struct {
	Configured bool `json:"configured"`
	Observed   bool `json:"observed"`
}

type MachineCapabilities struct {
	FileReceive          MachineCapability `json:"file_receive"`
	TunnelHost           MachineCapability `json:"tunnel_host"`
	TerminalHost         MachineCapability `json:"terminal_host"`
	SessionHost          MachineCapability `json:"session_host"`
	KeepAwake            MachineCapability `json:"keep_awake"`
	EnvironmentInjection MachineCapability `json:"environment_injection"`
}

type MachineSetupInput struct {
	Alias             string            `json:"alias"`
	Platform          string            `json:"platform"`
	Architecture      string            `json:"architecture"`
	DeviceType        string            `json:"device_type,omitempty"` // devicedetect.Detect(); "" is unknown
	WorkspaceRoot     string            `json:"workspace_root"`
	PublicIdentityKey string            `json:"public_identity_key"`
	RuntimeVersions   map[string]string `json:"runtime_versions"`
	// AliasExplicit: the user typed Alias (--name); a taken typed name is refused instead of numbered.
	AliasExplicit bool `json:"alias_explicit,omitempty"`
}

type MachineEnrollmentStart struct {
	ID             string    `json:"id"`
	BootstrapToken string    `json:"bootstrap_token"`
	ServerURL      string    `json:"server_url"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// MachineEnrollment is how far a started enrollment has come.
type MachineEnrollment struct {
	State          string `json:"state"`
	MachineID      string `json:"machine_id"`
	RequestedAlias string `json:"requested_alias"`
	FailureCode    string `json:"failure_code"`
}

func (c *Client) MachineEnrollment(ctx context.Context, id string) (MachineEnrollment, error) {
	var out MachineEnrollment
	err := c.do(ctx, http.MethodGet, "/v1/machine-enrollments/"+url.PathEscape(id), nil, &out)
	return out, err
}

// StartMachineEnrollment creates the single-use credential used by the
// dashboard, CLI, and TUI one-shot installers.
func (c *Client) StartMachineEnrollment(ctx context.Context, idempotencyKey string) (MachineEnrollmentStart, error) {
	return c.StartMachineEnrollmentIn(ctx, idempotencyKey, "")
}

// StartMachineEnrollmentIn is StartMachineEnrollment into a destination workspace ("personal" or a team slug;
// empty means personal). The server refuses a team the account may not add machines to (workspace_forbidden).
func (c *Client) StartMachineEnrollmentIn(ctx context.Context, idempotencyKey, workspace string) (MachineEnrollmentStart, error) {
	var out MachineEnrollmentStart
	if strings.TrimSpace(idempotencyKey) == "" {
		return out, errors.New("machine enrollment idempotency key is required")
	}
	body := map[string]string{}
	if workspace != "" {
		body["workspace"] = workspace
	}
	err := retryBusy(ctx, func() error {
		return c.doWithHeaders(ctx, http.MethodPost, "/v1/machine-enrollments", body, &out, http.Header{"Idempotency-Key": []string{idempotencyKey}})
	})
	return out, err
}

func (c *Client) CancelMachineEnrollment(ctx context.Context, id, key string) error {
	return c.doWithHeaders(ctx, http.MethodPost, "/v1/machine-enrollments/"+url.PathEscape(id)+"/cancel", nil, nil, http.Header{"Idempotency-Key": []string{key}})
}

func (c *Client) SetupMachine(ctx context.Context, input MachineSetupInput) (UserMachine, error) {
	var out UserMachine
	input.Alias = strings.ToLower(strings.TrimSpace(input.Alias))
	err := retryBusy(ctx, func() error { return c.do(ctx, http.MethodPost, "/v1/machines/setup", input, &out) })
	return out, err
}

type AuthenticatedMachineInstallationInput struct {
	Verifier               string `json:"verifier"`
	PublicIdentityKey      string `json:"public_identity_key"`
	InstallationGeneration int64  `json:"installation_generation"`

	SSHUser                 string `json:"ssh_user,omitempty"`
	SSHPort                 uint16 `json:"ssh_port,omitempty"`
	CanReuseRuntimeIdentity bool   `json:"can_reuse_runtime_identity,omitempty"`
}

type AuthenticatedMachineInstallation struct {
	ExpiresAt time.Time `json:"expires_at"`
}

func (c *Client) PrepareAuthenticatedMachineInstallation(ctx context.Context, machineID, operationID string, input AuthenticatedMachineInstallationInput) (AuthenticatedMachineInstallation, error) {
	if strings.TrimSpace(machineID) == "" || len(strings.TrimSpace(operationID)) < 8 {
		return AuthenticatedMachineInstallation{}, errors.New("authenticated machine installation request is invalid")
	}
	var out AuthenticatedMachineInstallation
	err := c.doWithHeaders(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/machine-installations", input, &out, http.Header{"Idempotency-Key": []string{operationID}})
	return out, err
}

type MachineControlCredential struct {
	Credential string    `json:"credential"`
	ExpiresAt  time.Time `json:"expires_at"`
}

func (c *Client) IssueMachineControlCredential(ctx context.Context, machineID, operationID string, proof []byte) (MachineControlCredential, error) {
	if strings.TrimSpace(machineID) == "" || len(operationID) < 8 || len(proof) == 0 {
		return MachineControlCredential{}, errors.New("machine control credential request is invalid")
	}
	var out MachineControlCredential
	path := "/v1/machines/" + url.PathEscape(machineID) + "/control-credentials"
	err := c.doWithHeaders(ctx, http.MethodPost, path, struct {
		OperationID string `json:"operation_id"`
	}{operationID}, &out, http.Header{"X-Paperboat-Machine-Proof": []string{base64.RawURLEncoding.EncodeToString(proof)}})
	return out, err
}

type RuntimeDiagnostics struct {
	WorkerGeneration    uint64     `json:"worker_generation"`
	OSBootID            string     `json:"os_boot_id,omitempty"`
	WorkerServiceScope  string     `json:"worker_service_scope"`
	ConnectorState      string     `json:"connector_state"`
	ConnectorGeneration uint64     `json:"connector_generation"`
	ObservedAt          *time.Time `json:"observed_at,omitempty"`
}

// Me fetches the authenticated user, validating the reused credential.
func (c *Client) Me(ctx context.Context) (Me, error) {
	var out Me
	err := c.do(ctx, http.MethodGet, "/v1/me", nil, &out)
	return out, err
}

// ListUserMachines returns every enrolled machine page using the
// server-authored cursor. Calling it never reveals connector credentials or
// local paths beyond the machine's declared scope.
func (c *Client) ListUserMachines(ctx context.Context) ([]UserMachine, error) {
	return c.ListUserMachinesFiltered(ctx, nil)
}

// ListUserMachinesPage reads at most maxItems machines, phones included, by the server's keyset cursor, filtered on the server
// (q, state, owner, tag), and the server's total (PQ-04).
func (c *Client) ListUserMachinesPage(ctx context.Context, filters url.Values, maxItems int) ([]UserMachine, int, error) {
	query := url.Values{"sort": {"alias"}}
	for _, key := range []string{"q", "state", "owner", "tag"} {
		if value := filters.Get(key); value != "" {
			query.Set(key, value)
		}
	}
	return collectKeysetPage[UserMachine](ctx, c, "/v1/machines", query, maxItems)
}

// ListUserMachinesFiltered is ListMachines without the phones: what can host a terminal, a command or a port.
func (c *Client) ListUserMachinesFiltered(ctx context.Context, filters url.Values) ([]UserMachine, error) {
	machines, err := c.ListMachines(ctx, filters)
	return slices.DeleteFunc(machines, func(m UserMachine) bool { return m.Phone != nil }), err
}

// ListMachines is every machine the server lists, computers and phones, in its order: online first, then by name.
func (c *Client) ListMachines(ctx context.Context, filters url.Values) ([]UserMachine, error) {
	query := url.Values{"sort": {"alias"}}
	for _, key := range []string{"q", "state", "owner"} {
		if value := filters.Get(key); value != "" {
			query.Set(key, value)
		}
	}
	return collectOffsetInventory[UserMachine](ctx, c, "/v1/machines", query)
}

// GetUserMachine reads one machine by id across every workspace the caller can see (personal and team),
// unlike the personal-only list. A machine removed from the caller's enrollment answers 410 user_machine_removed.
func (c *Client) GetUserMachine(ctx context.Context, machineID string) (UserMachine, error) {
	var out UserMachine
	if strings.TrimSpace(machineID) == "" {
		return out, errors.New("machine ID is required")
	}
	err := c.do(ctx, http.MethodGet, "/v1/machines/"+url.PathEscape(machineID), nil, &out)
	return out, err
}

// IsMachineRemoved reports the server's explicit answer that the machine record was removed from the caller's
// own enrollment (410 user_machine_removed). A 404 user_machine_not_found also covers live machines the caller
// cannot see, so it never counts.
func IsMachineRemoved(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Status == http.StatusGone && apiErr.Code == "user_machine_removed"
}

func (c *Client) DisconnectUserMachine(ctx context.Context, machineID string) error {
	if strings.TrimSpace(machineID) == "" {
		return errors.New("machine ID is required")
	}
	return c.do(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(machineID)+"/disconnect", nil, nil)
}

func (c *Client) RenameUserMachine(ctx context.Context, machineID, alias string) (UserMachine, error) {
	machineID = strings.TrimSpace(machineID)
	alias = strings.ToLower(strings.TrimSpace(alias))
	if machineID == "" || alias == "" {
		return UserMachine{}, errors.New("machine ID and alias are required")
	}
	alias = machinename.Sanitize(alias)
	if err := machinename.Validate(alias); err != nil {
		return UserMachine{}, err
	}
	var out UserMachine
	err := c.do(ctx, http.MethodPatch, "/v1/machines/"+url.PathEscape(machineID), map[string]string{"alias": alias}, &out)
	return out, err
}

// SetUserMachineDeviceType sets the user's device type for a machine (a shared/devicetype id); "" returns it to
// Automatic. The server validates the id (400 invalid_device_type).
func (c *Client) SetUserMachineDeviceType(ctx context.Context, machineID, deviceType string) (UserMachine, error) {
	if strings.TrimSpace(machineID) == "" {
		return UserMachine{}, errors.New("machine ID is required")
	}
	var out UserMachine
	err := c.do(ctx, http.MethodPatch, "/v1/machines/"+url.PathEscape(machineID), map[string]string{"device_type": deviceType}, &out)
	return out, err
}

func (c *Client) SetUserMachineAvailability(ctx context.Context, machineID, mode, idempotencyKey string, expectedVersion int64) (AvailabilityPolicy, error) {
	if strings.TrimSpace(machineID) == "" || (mode != "allow_sleep" && mode != "keep_awake") || strings.TrimSpace(idempotencyKey) == "" || expectedVersion < 0 {
		return AvailabilityPolicy{}, errors.New("valid machine availability input is required")
	}
	var out AvailabilityPolicy
	path := "/v1/machines/" + url.PathEscape(machineID) + "/availability-policy"
	err := c.doWithHeaders(ctx, http.MethodPut, path, map[string]any{"expected_version": expectedVersion, "mode": mode}, &out, http.Header{"Idempotency-Key": []string{idempotencyKey}})
	return out, err
}

// ReplaceUserMachine removes retiredID, the old record of this computer, in favour of the working
// replacementID, which takes its local address and name (POST /v1/machines/{id}/replace).
func (c *Client) ReplaceUserMachine(ctx context.Context, replacementID, retiredID string) error {
	if strings.TrimSpace(replacementID) == "" || strings.TrimSpace(retiredID) == "" {
		return errors.New("machine IDs are required")
	}
	body := map[string]string{"retired_machine_id": retiredID}
	return c.do(ctx, http.MethodPost, "/v1/machines/"+url.PathEscape(replacementID)+"/replace", body, nil)
}

func (c *Client) DeleteUserMachine(ctx context.Context, machineID string) error {
	if strings.TrimSpace(machineID) == "" {
		return errors.New("machine ID is required")
	}
	return c.do(ctx, http.MethodDelete, "/v1/machines/"+url.PathEscape(machineID), nil, nil)
}
