// Package recording is the wire contract of Teams session recordings between the server, the
// recording machine (host), the CLI and the console. Recordings are made and kept on the machine;
// the server keeps an index, the team recording key's public half and each permitted viewer's
// sealed copy of its private half, and issues replay tickets after writing the replay audit event.
// The segment format is not here: the server never reads recording bytes (cli/internal/recording).
package recording

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"github.com/pinksaucepasta/paperboat/shared/paging"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// Topic is the machine-event topic that moves when a machine's Policy may have changed.
const Topic = "recording_policy"

// PolicyPath is the machine-credential endpoint that returns this machine's Policies.
const PolicyPath = "/v1/machine/recording-policy"

// Who may start a recording by hand (team setting).
const (
	ManualStartAnyone = "anyone" // anyone attached to the terminal session
	ManualStartAdmins = "admins" // only Policy.AdminAccounts
)

// Why a recording started.
const (
	TriggerRule   = "rule"
	TriggerManual = "manual"
)

// Why a recording stopped or was deleted on the machine.
const (
	ReasonStopped      = "stopped"
	ReasonSessionEnded = "session_ended"
	ReasonQuota        = "quota"
	ReasonPolicy       = "policy"
	ReasonError        = "error"
	ReasonRetention    = "retention"
)

// Audit backlog event kinds (usermachines OfflineAuditEvent.Kind) that carry a Report.
const (
	KindStarted = "recording_started"
	KindStopped = "recording_stopped"
	KindDeleted = "recording_deleted"
)

// What a recording captured (Report.Kind, Recording.Kind). An exec recording's session id is the exec operation id.
const (
	KindTerminal = "terminal"
	KindExec     = "exec"
)

// Bounds of what a recording is called and what ran in it, both sealed (only recording key holders open them), of its
// sealed data key (cli/internal/recording SealedKey: the encapsulated key, then the ciphertext) and of an exec's OS user.
const (
	MaxNameSealedBytes    = hybridkem.Overhead + 256
	MaxCommandSealedBytes = hybridkem.Overhead + 1024
	KeySealedBytes        = hybridkem.Overhead + 32
	MaxRunAsBytes         = 128
)

// Index states of a recording.
const (
	StateRecording = "recording"
	StateDeleted   = "deleted" // removed from the machine; the row stays until server retention
)

// Replay ticket claims (a machine JWT checked by the host's verifier).
const (
	CredentialClass = "recording_replay"
	Scope           = "recording:read"
	ResourceKind    = "recording"
	// TicketLifetime bounds exp - iat; the host keeps the jti in its replay cache that long.
	TicketLifetime = 5 * time.Minute
)

// Bounds shared by producer and consumer.
const (
	MaxAccounts = 64
	// SealedBytes is the size of a sealed key bundle (cli/internal/recording bundle.go): the private key and the Ed25519
	// signing key, sealed with hybridkem.
	SealedBytes = hybridkem.Overhead + hybridkem.PrivateKeySize + ed25519.PrivateKeySize
	// MaxReportAge is how old a Report may be when it reaches the server (the audit backlog bound).
	MaxReportAge = 7 * 24 * time.Hour
)

// Key is the public half of one generation of the team recording key. Hosts seal each
// recording's data key to PublicKey. They pin generation 1 on first use and accept
// generation N+1 only when RotationSignature verifies under the pinned generation N
// SigningPublicKey (VerifyRotation).
type Key struct {
	Generation        int64  `json:"generation"`
	PublicKey         []byte `json:"public_key"`                   // MLKEM768-X25519, 1,216 bytes
	SigningPublicKey  []byte `json:"signing_public_key"`           // Ed25519, 32 bytes
	RotationSignature []byte `json:"rotation_signature,omitempty"` // by the previous generation's signing key; absent at generation 1
	// ResetPublicKey is the team owner's ENV vault writer public key (Ed25519) when this generation was made: the
	// identity the ENV team-vault reset signs with (server/internal/environment/vault_scopes_protocol.go parseVaultScope).
	// A machine pins it with generation 1 and accepts a RESET generation, one signed by it when nobody holds the previous
	// signing key (ResetSignature), only on that signature. Empty on keys made without it: those cannot be reset.
	ResetPublicKey []byte `json:"reset_public_key,omitempty"`
	ResetSignature []byte `json:"reset_signature,omitempty"` // by the previous generation's ResetPublicKey; instead of RotationSignature
}

// Policies is what one machine needs to decide recordings on its own, online and offline: one policy per workspace its
// sessions may be opened in. A team's machine has that team's alone; a personal machine its owner's personal one and one
// for each team it is shared into.
type Policies struct {
	Workspaces []Policy `json:"workspaces"`
}

// Policy is one workspace's recording policy on one machine. It decides only sessions opened in that workspace.
type Policy struct {
	Version int64 `json:"version"`
	// Enabled is false when the workspace may not record; Disabled then says why (ErrorTeamPlanRequired, ErrorOff).
	Enabled  bool   `json:"enabled"`
	Disabled string `json:"disabled,omitempty"`
	TeamID   string `json:"team_id"` // a team id, or PersonalScope of the machine's owner
	// TerminalAccounts and ExecAccounts are the members who may open a terminal, or run a command, on the machine in this
	// team (empty for a personal workspace: its owner alone). One no server credential names a workspace for belongs to this
	// team only when its account is listed for it.
	TerminalAccounts []string `json:"terminal_accounts"`
	ExecAccounts     []string `json:"exec_accounts"`
	// Keys are every generation of the team recording key, oldest first; the last is current. A host that
	// pinned generation g verifies g+1..last in order (VerifyRotation), so it catches up after missing
	// rotations while offline. Empty until an admin sets the key up.
	Keys           []Key    `json:"keys"`
	RecordAccounts []string `json:"record_accounts"`
	ManualStart    string   `json:"manual_start"`
	AdminAccounts  []string `json:"admin_accounts"` // owner and admins: stop rule recordings, start when admins-only
	RetentionDays  int      `json:"retention_days"`
	DiskQuotaMB    int      `json:"disk_quota_mb"`
}

// ValidManualStart reports whether v is a manual-start setting.
func ValidManualStart(v string) bool { return v == ManualStartAnyone || v == ManualStartAdmins }

// ValidSealed bounds a sealed key blob (a viewer's copy or a rotation's previous key).
func ValidSealed(b []byte) bool { return len(b) == SealedBytes }

// Valid checks a policy a machine received before it acts on it: the settings, the bounds, and a key chain of
// valid, consecutive generations from 1 (each rotation's signature is checked against the pinned key with
// VerifyRotation).
func (p Policy) Valid() bool {
	if !ValidManualStart(p.ManualStart) || p.RetentionDays < 1 || p.DiskQuotaMB < 1 || len(p.RecordAccounts) > maxPolicyAccounts || len(p.TerminalAccounts) > maxPolicyAccounts || len(p.ExecAccounts) > maxPolicyAccounts || len(p.AdminAccounts) > maxPolicyAccounts {
		return false
	}
	for i, k := range p.Keys {
		if !k.ValidKey() || k.Generation != int64(i)+1 {
			return false
		}
	}
	return p.TeamID != ""
}

// maxPolicyAccounts bounds a policy's account lists (team size is bounded well below it).
const maxPolicyAccounts = 100_000

// Report is the recording part of an audit backlog event (kinds KindStarted, KindStopped,
// KindDeleted).
type Report struct {
	RecordingID string `json:"recording_id"`
	TeamID      string `json:"team_id,omitempty"`     // started: the workspace the session was opened in (a team id or PersonalScope)
	SessionID   string `json:"session_id,omitempty"`  // started
	Kind        string `json:"kind,omitempty"`        // KindTerminal (also when empty) or KindExec; stored from started
	NameSealed  []byte `json:"name_sealed,omitempty"` // started: the terminal's name sealed to the team key
	// CommandSealed is what ran, sealed to the team key: an exec's command line (started), a terminal's window title
	// (started, and again on stopped when it changed).
	CommandSealed  []byte    `json:"command_sealed,omitempty"`
	KeySealed      []byte    `json:"key_sealed,omitempty"`       // started: the recording's data key as its segments carry it, sealed to the team key
	RunAs          string    `json:"run_as,omitempty"`           // KindExec, started: the OS user the command ran as
	ExitCode       *int32    `json:"exit_code,omitempty"`        // KindExec, stopped (a Windows code as its int32 bits)
	Trigger        string    `json:"trigger,omitempty"`          // started
	ActorAccountID string    `json:"actor_account_id,omitempty"` // manual start or stop
	KeyGeneration  int64     `json:"key_generation,omitempty"`   // started
	Accounts       []string  `json:"accounts,omitempty"`         // started: attached; stopped: everyone attached while recording
	Reason         string    `json:"reason,omitempty"`           // stopped, deleted
	Bytes          int64     `json:"bytes,omitempty"`            // stopped
	Segments       int64     `json:"segments,omitempty"`         // stopped
	StartedAt      time.Time `json:"started_at,omitzero"`        // started
	EndedAt        time.Time `json:"ended_at,omitzero"`          // stopped
}

var (
	idPattern          = lazyre.New(`^[A-Za-z0-9_.:-]{1,128}$`)
	recordingIDPattern = lazyre.New(`^rec_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// ValidRecordingID reports whether id has the host's rec_<uuid> form.
func ValidRecordingID(id string) bool { return recordingIDPattern.MatchString(id) }

// Unprintable reports a control or format character (Cc, Cf: escapes, bidi overrides) that must not reach a terminal.
func Unprintable(c rune) bool { return unicode.IsControl(c) || unicode.Is(unicode.Cf, c) }

// ErrInvalidReport is returned for a Report that does not fit its kind.
var ErrInvalidReport = errors.New("recording report is invalid")

// Validate checks r for kind; now bounds the times.
func (r Report) Validate(kind string, now time.Time) error {
	if !ValidRecordingID(r.RecordingID) || len(r.Accounts) > MaxAccounts || r.Bytes < 0 || r.Segments < 0 ||
		r.Kind != "" && r.Kind != KindTerminal && r.Kind != KindExec ||
		(r.Kind != KindExec || kind != KindStarted) && r.RunAs != "" ||
		kind != KindStarted && (r.NameSealed != nil || r.KeySealed != nil || r.TeamID != "") ||
		(kind == KindDeleted || kind == KindStopped && r.Kind == KindExec) && r.CommandSealed != nil ||
		r.NameSealed != nil && !ValidNameSealed(r.NameSealed) ||
		r.KeySealed != nil && len(r.KeySealed) != KeySealedBytes ||
		r.ExitCode != nil && kind != KindStopped || // the server keeps it for exec rows only, so a stop needs no kind
		r.CommandSealed != nil && (len(r.CommandSealed) == 0 || len(r.CommandSealed) > MaxCommandSealedBytes) ||
		len(r.RunAs) > MaxRunAsBytes || !utf8.ValidString(r.RunAs) || strings.ContainsFunc(r.RunAs, Unprintable) {
		return ErrInvalidReport
	}
	for _, a := range r.Accounts {
		if !idPattern.MatchString(a) {
			return ErrInvalidReport
		}
	}
	if r.ActorAccountID != "" && !idPattern.MatchString(r.ActorAccountID) {
		return ErrInvalidReport
	}
	inWindow := func(t time.Time) bool { return !t.Before(now.Add(-MaxReportAge)) && !t.After(now.Add(5*time.Minute)) }
	switch kind {
	case KindStarted:
		manual := r.Trigger == TriggerManual
		if !idPattern.MatchString(strings.TrimPrefix(r.TeamID, personalPrefix)) || !idPattern.MatchString(r.SessionID) || (r.Trigger != TriggerRule && !manual) || manual != (r.ActorAccountID != "") ||
			r.KeyGeneration < 1 || !inWindow(r.StartedAt) || !r.EndedAt.IsZero() || r.Reason != "" {
			return ErrInvalidReport
		}
	case KindStopped:
		if !slices.Contains([]string{ReasonStopped, ReasonSessionEnded, ReasonQuota, ReasonPolicy, ReasonError}, r.Reason) ||
			(r.Reason == ReasonStopped) != (r.ActorAccountID != "") || !inWindow(r.EndedAt) {
			return ErrInvalidReport
		}
	case KindDeleted:
		if r.Reason != ReasonRetention && r.Reason != ReasonQuota {
			return ErrInvalidReport
		}
	default:
		return ErrInvalidReport
	}
	return nil
}

// Recording is one index row as listed to accounts.
type Recording struct {
	ID          string `json:"id"`
	MachineID   string `json:"machine_id"`
	MachineName string `json:"machine_name"`
	SessionID   string `json:"session_id"`
	Kind        string `json:"kind"` // KindTerminal or KindExec
	// What the recording is called (the terminal's name, or what a person renamed it to) and what ran (an exec's command
	// line, a terminal's window title), each sealed to KeyGeneration's team key: open with List.ViewerKey and List.Chain.
	// Null when there is none or the caller may not replay the recording.
	NameSealed    []byte `json:"name_sealed"`
	CommandSealed []byte `json:"command_sealed"`
	// KindExec only, else null: the OS user and the exit code (null while running or when the host reported none).
	RunAs         *string    `json:"run_as"`
	ExitCode      *int32     `json:"exit_code"`
	KeyGeneration int64      `json:"key_generation"`
	Trigger       string     `json:"trigger"`
	StartedBy     string     `json:"started_by,omitempty"` // account, manual recordings only
	Accounts      []string   `json:"accounts"`
	StartedAt     time.Time  `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at,omitempty"`
	Bytes         int64      `json:"bytes"`
	Segments      int64      `json:"segments"`
	// ArchivedSegments of the recording's leading segments are in the team bucket (0 without one).
	ArchivedSegments int64  `json:"archived_segments"`
	State            string `json:"state"`
	// Shareable: the caller may share it (it ended, they may replay it, and its machine reported its data key).
	Shareable bool         `json:"shareable"`
	Share     *ShareStatus `json:"share"` // the live share, null when there is none
}

// List is GET /v1/teams/{team}/recordings?machine=&session=&kind=&limit=&offset=.
type List struct {
	Recordings []Recording        `json:"items"`
	Total      int64              `json:"total"`
	Pagination *paging.Pagination `json:"pagination,omitempty"`
	// ViewerKey is the caller's copy of the team's current key and Chain the links down to the oldest key generation
	// of the page's sealed names and commands (as Replay; partial when a reset broke it), so a holder opens them without
	// a replay; TeamID is their scope (the AAD, as Replay.TeamID). All absent when no listed recording has a sealed
	// name or command or the caller holds no copy.
	TeamID    string      `json:"team_id,omitempty"`
	ViewerKey *SealedKey  `json:"viewer_key,omitempty"`
	Chain     []ChainLink `json:"chain,omitempty"`
}

// SealedKey is a viewer's copy of one generation's private bundle (hybrid private key and Ed25519
// signing private key), HPKE-sealed by a client to the viewer's vault sharing key. Opaque to the
// server.
type SealedKey struct {
	Generation int64  `json:"generation"`
	Sealed     []byte `json:"sealed"`
}

// ChainLink opens older recordings after a rotation: SealedPrevious is the generation-1 private
// bundle sealed to Generation's public key.
type ChainLink struct {
	Generation     int64  `json:"generation"`
	SealedPrevious []byte `json:"sealed_previous"`
}

// ReplayRequest is POST /v1/recordings/{id}/replay with exactly one of the two client fields. The CLI names
// its client session: the peer network then admits it to the machine for the consumer peerconsumer.Recording
// until the ticket expires, and the ticket is bound to it. A browser sends its E2E public key hash
// and gets a browser ticket (role "recording") and a stream URL instead of a machine ticket.
type ReplayRequest struct {
	// Source "bucket" replays the archive in the team bucket, which needs no machine: no ticket is issued and
	// neither client field is sent. Empty replays from the recording's machine.
	Source string `json:"source,omitempty"`
	// Complete, with Source "bucket", refuses a copy that is not the whole recording: the machine then has more of it.
	Complete               bool   `json:"complete,omitempty"`
	CLIClientSessionID     string `json:"cli_client_session_id,omitempty"`
	BrowserPublicKeySHA256 string `json:"browser_public_key_sha256,omitempty"`
}

// SourceBucket is ReplayRequest.Source and Replay.Source of an archive replay.
const SourceBucket = "bucket"

// TicketRole is the browser channel role of a console recording replay ticket: the server issues it, the
// machine's credential check reads it.
const TicketRole = "recording"

// Replay answers ReplayRequest. The server wrote the replay audit event before answering.
type Replay struct {
	// Source is "bucket" for an archive replay: Segments then holds one presigned download per archived segment, in
	// order, and Final says the archive holds the whole recording. No ticket, stream or browser fields.
	Source        string                 `json:"source,omitempty"`
	Segments      []teambucket.Authority `json:"segments,omitempty"`
	Final         bool                   `json:"final,omitempty"`
	Ticket        string                 `json:"ticket,omitempty"`
	StreamURL     string                 `json:"stream_url,omitempty"` // browser form only
	MachineID     string                 `json:"machine_id"`
	TeamID        string                 `json:"team_id"`        // the aad of the viewer's copy and the chain
	KeyGeneration int64                  `json:"key_generation"` // the recording's
	Kind          string                 `json:"kind"`           // as Recording
	NameSealed    []byte                 `json:"name_sealed"`    // as Recording: open both with ViewerKey and Chain
	CommandSealed []byte                 `json:"command_sealed"`
	RunAs         *string                `json:"run_as"`
	ExitCode      *int32                 `json:"exit_code"`
	ViewerKey     SealedKey              `json:"viewer_key"`
	Chain         []ChainLink            `json:"chain"` // from ViewerKey.Generation down to KeyGeneration+1
	// Browser form only, as every browser ticket answer: the WebSocket subprotocols (the E2E protocol and
	// "pb-ticket.<ticket>"), the ticket's expiry, role "recording", and the machine owner's transport root the
	// browser pins before any byte moves (root_public_key base64url without padding, root_fingerprint hex).
	Subprotocols    []string  `json:"subprotocols,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	Role            string    `json:"role,omitempty"`
	EdgeNodeID      string    `json:"edge_node_id,omitempty"`
	OwnerAccountID  string    `json:"owner_account_id,omitempty"`
	RootKeyID       string    `json:"root_key_id,omitempty"`
	RootPublicKey   string    `json:"root_public_key,omitempty"`
	RootFingerprint string    `json:"root_fingerprint,omitempty"`
}

// Name is PUT /v1/recordings/{id}/name: a new name for a recording, sealed like Recording.NameSealed by someone who may
// replay it.
type Name struct {
	NameSealed []byte `json:"name_sealed"`
	// ShareNameSealed is the same name for the recording's share page (ShareKeys.NameSealed), when it is shared.
	ShareNameSealed []byte `json:"share_name_sealed,omitempty"`
}

// ValidNameSealed bounds a sealed name.
func ValidNameSealed(b []byte) bool { return len(b) > 0 && len(b) <= MaxNameSealedBytes }

// Viewer is one account with replay permission somewhere in the team.
type Viewer struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey []byte `json:"sharing_public_key,omitempty"` // empty: no vault yet, cannot be sealed for
	HasGrant         bool   `json:"has_grant"`                    // holds a copy of the current generation
}

// KeyState is GET /v1/teams/{team}/recording-key.
type KeyState struct {
	Key     *Key     `json:"key"`
	Viewers []Viewer `json:"viewers"`
	// CanCreate: the caller may make the first key (POST recording-key still decides).
	CanCreate bool `json:"can_create"`
	// MyKey is the caller's own copy of the current generation, so a holder can seal it for viewers added later;
	// absent when the caller has none or it is not sealed to their current vault.
	MyKey *SealedKey `json:"my_key,omitempty"`
}

// Grant is one sealed copy for one viewer, bound to the sharing key it was sealed to.
type Grant struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey []byte `json:"sharing_public_key"`
	Sealed           []byte `json:"sealed"`
}

// KeyCreate is POST /v1/teams/{team}/recording-key: generation 1, or a rotation signed by the
// current generation's signing key with the current private bundle sealed to the new key.
type KeyCreate struct {
	Key            Key     `json:"key"`
	SealedPrevious []byte  `json:"sealed_previous,omitempty"`
	Grants         []Grant `json:"grants"`
}

// GrantsPut is PUT /v1/teams/{team}/recording-key/grants.
type GrantsPut struct {
	Generation int64   `json:"generation"`
	Grants     []Grant `json:"grants"`
}

// Live recording state and control on a terminal attachment (terminal.v1, browser E2E or native). The actor of a
// control request is the attachment's account; the host decides with Policy (start: Enabled, a key, and anyone or
// an admin per ManualStart; stop: a manual recording by its starter or an admin, a rule recording only by an admin).
const (
	ActionStart    = "record-start" // request {"action":ActionStart,"session_id"}; answers {"recording":State}
	ActionStop     = "record-stop"  // request {"action":ActionStop,"session_id"}; answers {}
	EventRecording = "recording"    // stream event Event
)

// Event is the stream event EventRecording: the session's recording started (Recording set) or stopped (nil).
type Event struct {
	Event     string `json:"event"`
	SessionID string `json:"session_id"`
	Recording *State `json:"recording"`
}

// Replay stream on the machine (browser E2E or native consumer peerconsumer.Recording): request {"action":ReadAction,
// "recording_id"} on Capability, then binary frames each carrying one segment file behind a 4-byte big-endian
// length, then the event {"event":EventStreamEnd,"segments":n}.
const (
	Capability     = "recording.v1"
	ReadAction     = "read"
	EventStreamEnd = "recording_stream_end"
)

// Control refusals (terminal error codes), one per reason; not_found_or_forbidden is the terminal's own. A start is
// also refused with ErrorTeamPlanRequired, ErrorKeyUnavailable (no key yet) and ErrorForbidden (a team machine).
const (
	ErrorUnavailable   = "recording_unavailable"    // the machine's service has no recorder
	ErrorStorage       = "recording_storage_failed" // the recording could not be written to the machine's disk
	ErrorPolicyPending = "recording_policy_pending" // the machine has not received its recording policy yet
	ErrorOff           = "recording_off"            // the machine's team is suspended or deleted
	ErrorKeyUnverified = "recording_key_unverified" // the key does not follow the one the machine pinned
	ErrorOwnerOnly     = "recording_owner_only"     // a personal machine, and the caller is not its owner
	// ErrorWorkspaceUnknown: the machine cannot tell which team the session is opened in, and one of them records it; or the
	// team asked for does not allow it.
	ErrorWorkspaceUnknown = "recording_workspace_unknown"
	ErrorActive           = "recording_active"   // start while already recording
	ErrorInactive         = "recording_inactive" // stop while not recording
)

// StartRefusal reports whether code is a machine's refusal to record at all.
func StartRefusal(code string) bool {
	switch code {
	case ErrorUnavailable, ErrorStorage, ErrorPolicyPending, ErrorOff, ErrorKeyUnverified, ErrorOwnerOnly, ErrorTeamPlanRequired, ErrorKeyUnavailable, ErrorForbidden, ErrorWorkspaceUnknown:
		return true
	}
	return false
}

// SetupRefusal reports whether code may only mean that the machine still waits for its workspace's first key or for the
// policy that carries it: whoever may make that key checks with the server and starts again.
func SetupRefusal(code string) bool {
	return code == ErrorKeyUnavailable || code == ErrorPolicyPending || code == ErrorTeamPlanRequired || code == ErrorOff
}

// State is a session's live recording: in the attach snapshot (Snapshot.recording) before any output frame, absent
// when not recording, and in every EventRecording event (null when it stopped). Every attached client shows REC
// while it is present.
type State struct {
	ID        string    `json:"id"`
	Trigger   string    `json:"trigger"`
	StartedBy string    `json:"started_by,omitempty"` // manual recordings
	StartedAt time.Time `json:"started_at"`
}

// Valid checks a State a client received.
func (s State) Valid() bool {
	return ValidRecordingID(s.ID) && !s.StartedAt.IsZero() &&
		(s.Trigger == TriggerRule && s.StartedBy == "" || s.Trigger == TriggerManual && idPattern.MatchString(s.StartedBy))
}

// Typed error codes.
const (
	ErrorTeamPlanRequired = "team_plan_required"
	ErrorNotFound         = "recording_not_found"
	ErrorForbidden        = "recording_forbidden"
	ErrorKeyUnavailable   = "recording_key_unavailable"
	ErrorKeyPending       = "recording_key_pending"
	ErrorKeyConflict      = "recording_key_conflict" // generation is not current+1, or a bad rotation signature
	ErrorRecordingDeleted = "recording_deleted"
)

const rotationDomain = "paperboat.recording-key.rotation.v2"

const resetDomain = "paperboat.recording-key.reset.v1"

func signedMessage(domain, teamID string, generation int64, publicKey, signingPublicKey, resetPublicKey []byte) []byte {
	out := []byte(domain)
	for _, part := range [][]byte{[]byte(teamID), binary.BigEndian.AppendUint64(nil, uint64(generation)), publicKey, signingPublicKey, resetPublicKey} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(part)))
		out = append(out, part...)
	}
	return out
}

// RotationMessage is the exact byte string a rotation signature covers: the new generation's keys and the reset key it
// carries, so nobody but a holder of the previous signing key can change who may reset.
func RotationMessage(teamID string, generation int64, publicKey, signingPublicKey, resetPublicKey []byte) []byte {
	return signedMessage(rotationDomain, teamID, generation, publicKey, signingPublicKey, resetPublicKey)
}

// ResetMessage is what a reset signature covers (its own domain, so a rotation signature is never a reset one).
func ResetMessage(teamID string, generation int64, publicKey, signingPublicKey, resetPublicKey []byte) []byte {
	return signedMessage(resetDomain, teamID, generation, publicKey, signingPublicKey, resetPublicKey)
}

// ValidKey checks sizes and generation: generation 1 has no signature, a later one exactly one of a rotation (a holder of
// the previous key) or a reset (the pinned reset key).
func (k Key) ValidKey() bool {
	signatures := 0
	for _, signature := range [][]byte{k.RotationSignature, k.ResetSignature} {
		if len(signature) != 0 {
			signatures++
			if len(signature) != ed25519.SignatureSize {
				return false
			}
		}
	}
	return k.Generation >= 1 && len(k.PublicKey) == hybridkem.PublicKeySize && len(k.SigningPublicKey) == ed25519.PublicKeySize &&
		(len(k.ResetPublicKey) == 0 || len(k.ResetPublicKey) == ed25519.PublicKeySize) && signatures == min(int(k.Generation-1), 1)
}

// VerifyRotation reports whether next is a valid successor of previous for team signed by previous's signing key.
func VerifyRotation(teamID string, previous, next Key) bool {
	return previous.ValidKey() && next.ValidKey() && next.Generation == previous.Generation+1 && len(next.RotationSignature) != 0 &&
		ed25519.Verify(previous.SigningPublicKey, RotationMessage(teamID, next.Generation, next.PublicKey, next.SigningPublicKey, next.ResetPublicKey), next.RotationSignature)
}

// VerifyReset reports whether next is a reset successor of previous: signed by the reset key previous carries (the team
// owner's ENV writer key, pinned with generation 1), for when nobody holds previous's signing key. It is checked exactly
// like a rotation by machines, so only that owner key can replace a key nobody holds.
func VerifyReset(teamID string, previous, next Key) bool {
	return previous.ValidKey() && next.ValidKey() && next.Generation == previous.Generation+1 && len(next.ResetSignature) != 0 &&
		len(previous.ResetPublicKey) == ed25519.PublicKeySize &&
		ed25519.Verify(previous.ResetPublicKey, ResetMessage(teamID, next.Generation, next.PublicKey, next.SigningPublicKey, next.ResetPublicKey), next.ResetSignature)
}

// VerifyLink is how a machine and the server accept one step of the chain: a rotation by a holder, or a reset by the owner.
func VerifyLink(teamID string, previous, next Key) bool {
	return VerifyRotation(teamID, previous, next) || VerifyReset(teamID, previous, next)
}

// A personal workspace (Free and Pro) records under the scope "personal:<account>" wherever a team's id would
// stand (Policy.TeamID, Replay.TeamID, the aad of its key copies): a team id never holds ':'. The API and
// credentials name that workspace "personal".
const (
	PersonalWorkspace = "personal"
	personalPrefix    = PersonalWorkspace + ":"
)

// PersonalScope is the recording scope of account's personal workspace.
func PersonalScope(account string) string { return personalPrefix + account }

// IsPersonalScope reports whether scope is a personal workspace's.
func IsPersonalScope(scope string) bool { return strings.HasPrefix(scope, personalPrefix) }

// WorkspaceOf is the workspace a recording scope belongs to: "personal", or the team id itself.
func WorkspaceOf(scope string) string {
	if IsPersonalScope(scope) {
		return PersonalWorkspace
	}
	return scope
}
