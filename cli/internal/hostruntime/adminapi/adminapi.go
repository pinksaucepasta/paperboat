// Package adminapi is paperboatd's admin socket: one JSON request and one JSON response per
// connection, over statedir.AdminSocket() (Unix, mode 0666 in a root-owned 0755 directory) or statedir.AdminPipe()
// (Windows, pipe ACL: SYSTEM and Administrators full, Authenticated Users connect only; the server checks the
// client token). Clients verify the server before sending anything: Unix, the peer is root (or, in user mode, the
// client's own account) and RunDir is root-owned; Windows, the pipe was created by SYSTEM/Administrators with an
// exclusive DACL and, where the client may read it, the serving process runs as SYSTEM.
//
// The server decides who may run each operation from kernel peer credentials (ospeer on Unix, the pipe client's
// token on Windows), never from anything the client says. Admin = uid 0 on Unix (user mode: the service's own
// uid); on Windows SYSTEM, or CheckTokenMembership(Administrators) on the client token, which is false for a
// token that is not elevated. User = the recorded login user (install.json uid / SID). The CLI never decides; it only escalates (sudo/UAC) or
// prints the exact command when the server answers RoleRequired with RoleAdmin.
package adminapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/lanscan"
	services "github.com/pinksaucepasta/paperboat/shared/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// Op names one admin operation.
type Op string

const (
	// Anyone.
	OpStatus Op = "status"
	// Login user or administrator.
	OpOnline            Op = "online"              // start the host child and clear root/offline (pb daemon start)
	OpOffline           Op = "offline"             // stop the host child, write root/offline (pb daemon stop)
	OpRestartHost       Op = "restart-host"        // stop and start the host child (doctor --repair, after sign-in)
	OpReset             Op = "reset"               // stop host child, wipe user/ (keeps root/install.json), start again
	OpRepair            Op = "repair"              // re-create directories/ownership, restart host child, repair managed sshd (Windows)
	OpUpdateNow         Op = "update-now"          // go up to the version this computer's server names (no caller-supplied source)
	OpToServerVersion   Op = "to-server-version"   // go to that version, also down once the person agreed (ToServerVersionArgs)
	OpUpdateState       Op = "update-state"        // last update result, current/previous version
	OpKeepAwake         Op = "keep-awake"          // the host child hands over the availability policy it resolved
	OpSSHAuthorizedKeys Op = "ssh-authorized-keys" // PaperboatSshd's authorized keys (Windows; Unix: unavailable)
	OpUpdateSettings    Op = "update-settings"     // automatic updates on/off, maintenance time (never a source)
	OpSetRoute          Op = "set-route"           // the rollout route paperboatd's own requests carry (root/route; pb config set route)
	OpUpdateFrom        Op = "update-from"         // install a release file an administrator names (rootupdate verifies it)
	OpJoinVersion       Op = "join-version"        // bring a computer that belongs nowhere up to the version of the server it joins
	OpTrust             Op = "trust"               // re-run the machine guard's browser certificate trust (its own domain; no args)
	OpFailures          Op = "failures"            // paperboatd's and the machine guard's recorded warnings and errors, for a bug report
	// This installation's own host worker only (refusal): macOS hides the neighbour table from, and may keep the local
	// network from, a program that does not run as root.
	OpLANScan Op = "lan-scan" // look for hosts on this Mac's networks (warm, or one neighbour's MAC; macOS only)
	OpLANOpen Op = "lan-open" // open a socket to one host of this Mac's own networks and hand it over (macOS only)
	// Administrator (root; SYSTEM or an elevated Administrators member on Windows) only.
	OpUninstall  Op = "uninstall"   // stop both children and the machine guard, then answer; the root CLI then purges the guard and runs hostinstall.Uninstall
	OpSetUser    Op = "set-user"    // change the login user: stop children, chown user/, record, start
	OpRecipeBind Op = "recipe-bind" // write root/recipe-binding.json from a pbr_ token and enroll
	OpBindOwner  Op = "bind-owner"  // the login user's pb login pins its account for managed SSH (Windows)
)

// Codes of a refused update that pb --json passes on; rootupdate changed nothing.
const (
	CodeUpdateBusy = "update_busy"
	CodeDiskFull   = "insufficient_disk_space"
)

// Role is the caller's class as the server sees it.
type Role string

const (
	RoleOther Role = "other" // any other local account: status only
	RoleUser  Role = "user"  // the recorded login user
	RoleAdmin Role = "admin" // root / SYSTEM / administrator
)

// Required is the minimum role for each operation. The server refuses an unknown op.
var Required = map[Op]Role{
	OpStatus: RoleOther, OpUpdateState: RoleOther,
	OpOnline: RoleUser, OpOffline: RoleUser, OpRestartHost: RoleUser, OpReset: RoleUser, OpRepair: RoleUser, OpUpdateNow: RoleUser, OpToServerVersion: RoleUser,
	OpKeepAwake: RoleUser, OpSSHAuthorizedKeys: RoleUser, OpUpdateSettings: RoleUser, OpSetRoute: RoleUser, OpUpdateFrom: RoleAdmin, OpJoinVersion: RoleAdmin, OpTrust: RoleAdmin,
	OpUninstall: RoleAdmin, OpSetUser: RoleAdmin, OpRecipeBind: RoleAdmin,
	OpBindOwner: RoleUser, OpLANScan: RoleUser, OpLANOpen: RoleUser, OpFailures: RoleUser,
}

// Allowed reports whether role may run op.
func Allowed(op Op, role Role) bool {
	need, ok := Required[op]
	if !ok {
		return false
	}
	switch need {
	case RoleOther:
		return true
	case RoleUser:
		return role == RoleUser || role == RoleAdmin
	default:
		return role == RoleAdmin
	}
}

// Request is one admin call. Args is per-op JSON (SetUserArgs, RecipeBindArgs).
type Request struct {
	Op   Op              `json:"op"`
	Args json.RawMessage `json:"args,omitempty"`
}

type SetUserArgs struct {
	User string `json:"user"`
}

// RecipeBindArgs carries the pbr_ token and the machine name pb pair --name gave (empty: the host name). Limits:
// token <= 4 KiB, name recipeenv.ValidName; the server validates format before use.
type RecipeBindArgs struct {
	Token string `json:"token"`
	Name  string `json:"name,omitempty"`
}

// KeepAwakeArgs are the arguments of the keep-awake operation; Reason is at most 200 bytes. Version is the
// availability policy version the host child resolved; paperboatd keeps it with the state it applied.
type KeepAwakeArgs struct {
	On      bool   `json:"on"`
	Version int64  `json:"version"`
	Reason  string `json:"reason,omitempty"`
}

// Observation is OpKeepAwake's result: what paperboatd applied for that policy and what it saw. Status is
// "applied", or "error"/"unsupported" with an ErrorCode; the host child reports it to the server as is.
type Observation struct {
	On                 bool      `json:"on"`
	Version            int64     `json:"version"`
	Status             string    `json:"status"`
	ErrorCode          string    `json:"error_code,omitempty"`
	ObservedAt         time.Time `json:"observed_at"`
	HostServiceVersion string    `json:"host_service_version"`
	UpdateRollbacks    uint64    `json:"update_rollbacks"`
	UpdateHealth       string    `json:"update_health"` // unknown | healthy | recovery_required
}

// UpdateFromArgs names a local pb build by absolute path. Only an administrator may send it; rootupdate opens it
// without following links and trusts it by custody (owned by root/Administrators, not writable by others; Windows
// also checks its signature).
type UpdateFromArgs struct {
	Path  string `json:"path"`
	Force bool   `json:"force,omitempty"` // install a build that is not newer, or skip only the native signature (rootupdate logs it)
}

// ToServerVersionArgs goes with OpToServerVersion. Agreed is the older version the person said yes to; empty only asks. paperboatd asks the server
// itself and refuses another version than the one it names now.
type ToServerVersionArgs struct {
	Agreed string `json:"agreed,omitempty"`
}

// JoinVersionArgs names the version of the server this computer is about to join. No server is recorded yet, so the caller
// names it; that is why only an administrator may send it. paperboatd installs it only when our signed list has it.
type JoinVersionArgs struct {
	Version string `json:"version"`
}

// UpdateSettingsArgs changes only what is set. LocalTime is HH:MM; rootupdate validates it.
type UpdateSettingsArgs struct {
	Enabled   *bool  `json:"enabled,omitempty"`
	LocalTime string `json:"local_time,omitempty"`
}

// SetRouteArgs sets the rollout route paperboatd's own requests carry; empty clears it. The login user's config
// holds it for pb and the host child, and paperboatd never reads user/, so this is how root learns it.
type SetRouteArgs struct {
	Route string `json:"route"`
}

// SSHAuthorizedKeysArgs carries the server-signed managed-SSH CA set (shared/managedssh CASetClaims, a compact JWT)
// that replaces the previous one. paperboatd verifies it before writing anything, so the login user cannot invent a
// CA, empty the revocation list or replay an older set. Empty Signed removes every managed CA and revocation.
type SSHAuthorizedKeysArgs struct {
	Signed string `json:"signed,omitempty"`
}

// BindOwnerArgs is pb login's on Windows: the account (id and email) the login user signed in as, that session's
// access token and the server it signed in to. Trust is per OS user: only the recorded login
// user's own processes may send it. paperboatd refuses another server than its own before sending the token anywhere,
// then asks the server itself (GET /v1/me with the token, over its own transport) and pins the account only when that
// answer is this id and email; PaperboatSshd then trusts only CA sets signed for it.
type BindOwnerArgs struct {
	AccountID   string `json:"account_id"`
	Email       string `json:"email"`
	AccessToken string `json:"access_token"`
	Issuer      string `json:"issuer"`
	// MachineID is this computer's machine as pb knows it: signing in on a team's machine changes no trust.
	MachineID string `json:"machine_id,omitempty"`
}

// RecipeBound is OpRecipeBind's result: the account the recipe's session named, which managed SSH now trusts (Windows).
type RecipeBound struct {
	OwnerAccountID string `json:"owner_account_id,omitempty"`
}

// LANScanArgs is all a caller chooses about a scan: never an interface or a command. MACOf asks for one neighbour's
// MAC instead of a scan; paperboatd answers only for a host on this machine's own subnets. Sweep asks which TCP ports
// of one host of those subnets are open.
type LANScanArgs struct {
	Warm  bool       `json:"warm"`
	MACOf netip.Addr `json:"mac_of,omitzero"`
	Sweep *LANSweep  `json:"sweep,omitempty"`
}

// LANSweep is part of a check of one device's ports. paperboatd bounds the ports, the connections at once and the rate.
type LANSweep struct {
	Address netip.Addr    `json:"address"`
	Ports   []int         `json:"ports"`
	Tempo   lanscan.Tempo `json:"tempo"`
}

// LANOpenArgs names one host this machine already admitted: TCP or UDP for a socket connected to it, or Wake for the socket its
// Wake-on-LAN packet is sent on. paperboatd checks the address again and answers with the socket itself.
type LANOpenArgs struct {
	TCP  netip.AddrPort `json:"tcp,omitzero"`
	UDP  netip.AddrPort `json:"udp,omitzero"`
	Wake netip.Addr     `json:"wake,omitzero"`
}

// LANOpened is OpLANOpen's result when the system refused the connection at once: its error number, for the worker to
// name the reason as if it had dialed itself.
type LANOpened struct {
	Errno int `json:"errno,omitempty"`
}

// LANScan is OpLANScan's result, bounded by lanscan.MaxItems and lanscan.MaxReport.
type LANScan struct {
	Items []services.Neighbor `json:"items"`
	MAC   string              `json:"mac,omitempty"` // MACOf's answer
	Open  []int               `json:"open,omitempty"`
	Tempo *lanscan.Tempo      `json:"tempo,omitempty"` // Sweep's, for the next part
}

// Response is the answer. Error is a user-facing sentence; Code is stable for the CLI.
type Response struct {
	OK           bool            `json:"ok"`
	Code         string          `json:"code,omitempty"` // "role_required", "not_installed", "unknown_op", "failed", "unavailable"
	Error        string          `json:"error,omitempty"`
	RoleRequired Role            `json:"role_required,omitempty"`
	LoginUser    string          `json:"login_user,omitempty"` // set on role_required, for "Paperboat on this computer is used by X"
	Result       json.RawMessage `json:"result,omitempty"`

	file *os.File // OpLANOpen's socket, sent beside the answer
}

// Status is OpStatus's result.
type Status struct {
	Version     string `json:"version"`
	LoginUser   string `json:"login_user"`
	Online      bool   `json:"online"`       // host child wanted
	HostRunning bool   `json:"host_running"` // host child process alive
	HostReady   bool   `json:"host_ready"`   // the host child serves (hostd too once paired)
	Sessions    bool   `json:"sessions"`     // sessions child alive
	Root        bool   `json:"root"`         // paperboatd runs as root/SYSTEM (false in user mode)
	RecipeBound bool   `json:"recipe_bound"`
	Update      string `json:"update,omitempty"` // last update outcome sentence
	// HostFailure is why the host child last failed to start or ended by itself, until one is ready again.
	HostFailure string `json:"host_failure,omitempty"`
	// ControlURL is the server the installation uses (install.json, which only root can read).
	ControlURL string `json:"control_url,omitempty"`
}

// Supervisor is what paperboatd gives the admin server. Every method is called only after
// the role check passed.
type Supervisor interface {
	Status(ctx context.Context) Status
	SetOnline(ctx context.Context, online bool) error
	RestartHost(ctx context.Context) error
	Reset(ctx context.Context) error
	Repair(ctx context.Context) error
	UpdateNow(ctx context.Context) (json.RawMessage, error)
	ToServerVersion(ctx context.Context, args ToServerVersionArgs) (json.RawMessage, error)
	JoinVersion(ctx context.Context, args JoinVersionArgs) (json.RawMessage, error)
	UpdateState(ctx context.Context) (json.RawMessage, error)
	Uninstall(ctx context.Context) error
	SetUser(ctx context.Context, args SetUserArgs) error
	RecipeBind(ctx context.Context, args RecipeBindArgs) (RecipeBound, error)
	KeepAwake(ctx context.Context, args KeepAwakeArgs) (Observation, error)
	SSHAuthorizedKeys(ctx context.Context, args SSHAuthorizedKeysArgs) error
	BindOwner(ctx context.Context, args BindOwnerArgs) error
	UpdateSettings(ctx context.Context, args UpdateSettingsArgs) error
	SetRoute(ctx context.Context, args SetRouteArgs) error
	UpdateFrom(ctx context.Context, args UpdateFromArgs) (json.RawMessage, error)
	Trust(ctx context.Context) error
	LANScan(ctx context.Context, args LANScanArgs) (LANScan, error)
	LANOpen(args LANOpenArgs) (*os.File, error)
	LoginUser() string
	// HostWorker reports whether pid is a process of the running host child itself (not a command it started for a user).
	HostWorker(pid int) bool
}

var (
	// ErrUnavailable: paperboatd is not running (no socket / pipe).
	ErrUnavailable = errors.New("the Paperboat service is not running on this computer")
	// ErrRoleRequired wraps a role_required answer; use errors.As with *RoleError.
	ErrRoleRequired = errors.New("this needs another account")
)

// RoleError is returned by Call when the server answered role_required.
type RoleError struct {
	Need      Role
	LoginUser string
	Message   string
}

func (e *RoleError) Error() string { return e.Message }
func (e *RoleError) Unwrap() error { return ErrRoleRequired }

// MaxMessage bounds a request or response body. The largest is the signed managed-SSH CA set.
const MaxMessage = wire.MaxCASetTokenBytes + 64<<10
