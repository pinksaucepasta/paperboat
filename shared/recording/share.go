package recording

import (
	"time"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/teambucket"
)

// Who opens a shared recording: the names tunnels use for their viewer audience.
const (
	SharePublic = "public"          // anyone with the link
	ShareEmails = "specific_emails" // people signed in with a verified address on the list
	ShareTeam   = "team"            // the signed-in members of the team whose recording it is
)

// Why a workspace cannot share to an audience (ShareState).
const (
	ShareRefusedPolicy = "policy" // the workspace policy's recording_sharing
	ShareRefusedPlan   = "plan"   // the Free plan shares with chosen people only
)

// Answers of a share's page.
const (
	ErrorShareSignIn     = "recording_share_sign_in"     // 401: chosen people or a team only, and nobody is signed in
	ErrorShareNotAllowed = "recording_share_not_allowed" // 403: this account is not one of them
	ErrorShareEnded      = "recording_share_ended"       // 404: no such share any more, whatever ended it
	ErrorShareBusy       = "recording_share_busy"        // 429: too many people are watching
)

// Bounds of a share's sealed fields (cli/internal/recording share.go).
const (
	shareSecretSealedBytes = hybridkem.Overhead + 32
	shareKeySealedBytes    = 12 + 32 + 16 // nonce, data key, tag
	MaxShareTTL            = 365 * 24 * time.Hour
	MinShareTTL            = 5 * time.Minute
)

// SharePath is the console page of a share; its link is <console>/r/<id>#<secret>. The secret never reaches a server.
const SharePath = "/r/"

var shareIDPattern = lazyre.New(`^rsh_[A-Za-z0-9_-]{22}$`)

// ValidShareID reports whether id is a share's.
func ValidShareID(id string) bool { return shareIDPattern.MatchString(id) }

// ShareStatus is who a live share is for and until when (null: until it is stopped).
type ShareStatus struct {
	Audience  string     `json:"audience"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// ShareKeys is what the server stores of a share's keys, none of which it can open: the link's secret sealed to the
// recording key (so whoever may replay can copy the link again), and the recording's data key and name under the secret.
type ShareKeys struct {
	SecretSealed []byte `json:"secret_sealed"`
	KeySealed    []byte `json:"key_sealed"`
	NameSealed   []byte `json:"name_sealed"`
}

// Valid bounds the sealed fields; a share may have no name.
func (k ShareKeys) Valid() bool {
	return len(k.SecretSealed) == shareSecretSealedBytes && len(k.KeySealed) == shareKeySealedBytes && (k.NameSealed == nil || ValidNameSealed(k.NameSealed))
}

// Share is a recording's live share as someone who may replay the recording sees it.
type Share struct {
	ID            string    `json:"id"`
	AllowedEmails []string  `json:"allowed_emails"` // ShareEmails only
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	SecretSealed  []byte    `json:"secret_sealed"`
	ShareStatus
}

// ShareState is GET /v1/recordings/{id}/share: the live share if there is one, what the workspace refuses, and what a
// client needs to make a share or read its link again (as Replay; the names and the data key are the recording's).
type ShareState struct {
	Share *Share `json:"share"`
	// PublicRefused and EmailsRefused are why an audience is not available ("" when it is): ShareRefusedPolicy or
	// ShareRefusedPlan.
	PublicRefused string      `json:"public_refused"`
	EmailsRefused string      `json:"emails_refused"`
	TeamID        string      `json:"team_id"`
	KeyGeneration int64       `json:"key_generation"`
	KeySealed     []byte      `json:"key_sealed"`
	NameSealed    []byte      `json:"name_sealed"`
	CommandSealed []byte      `json:"command_sealed"`
	ViewerKey     SealedKey   `json:"viewer_key"`
	Chain         []ChainLink `json:"chain"`
}

// ShareCreate is POST /v1/recordings/{id}/share.
type ShareCreate struct {
	Audience      string   `json:"audience"`
	AllowedEmails []string `json:"allowed_emails,omitempty"`
	TTLSeconds    int64    `json:"ttl_seconds,omitempty"` // 0: until it is stopped
	ShareKeys
}

// ShareUpdate is PATCH /v1/recordings/{id}/share; what is absent stays.
type ShareUpdate struct {
	Audience      string   `json:"audience,omitempty"`
	AllowedEmails []string `json:"allowed_emails,omitempty"` // read with Audience only
	TTLSeconds    *int64   `json:"ttl_seconds,omitempty"`    // from now; 0: until it is stopped
}

// ValidShareTTL bounds a share's lifetime in seconds; 0 is no end.
func ValidShareTTL(seconds int64) bool {
	return seconds == 0 || seconds >= int64(MinShareTTL/time.Second) && seconds <= int64(MaxShareTTL/time.Second)
}

// ShareOpen is POST /v1/recording-shares/{id}/open: the page of a share, with a browser's E2E public key hash to read
// the recording from its machine, or Source SourceBucket to read the copy in the team bucket.
type ShareOpen struct {
	Source                 string `json:"source,omitempty"`
	Complete               bool   `json:"complete,omitempty"` // as ReplayRequest.Complete
	BrowserPublicKeySHA256 string `json:"browser_public_key_sha256,omitempty"`
}

// SharedRecording is what a visitor gets: the recording's sealed key and name, which their link's secret opens, when it
// was made, and one read of its bytes. It says nothing else of the account or the machine; MachineID and the root are
// opaque values the browser checks the encrypted channel with. Without a ticket or segments the machine is offline:
// Archived says a copy can be read from the bucket.
type SharedRecording struct {
	RecordingID   string    `json:"recording_id"`
	KeyGeneration int64     `json:"key_generation"`
	KeySealed     []byte    `json:"key_sealed"`
	NameSealed    []byte    `json:"name_sealed"`
	Kind          string    `json:"kind"`
	StartedAt     time.Time `json:"started_at"`
	EndedAt       time.Time `json:"ended_at"`
	Archived      bool      `json:"archived"`

	Segments []teambucket.Authority `json:"segments,omitempty"`
	Final    bool                   `json:"final,omitempty"`

	Ticket          string    `json:"ticket,omitempty"`
	StreamURL       string    `json:"stream_url,omitempty"`
	Subprotocols    []string  `json:"subprotocols,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	MachineID       string    `json:"machine_id,omitempty"`
	OwnerAccountID  string    `json:"owner_account_id,omitempty"`
	RootKeyID       string    `json:"root_key_id,omitempty"`
	RootPublicKey   string    `json:"root_public_key,omitempty"`
	RootFingerprint string    `json:"root_fingerprint,omitempty"`
}
