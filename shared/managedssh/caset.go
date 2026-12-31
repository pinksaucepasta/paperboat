package managedssh

import (
	"errors"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clockleeway"
)

const (
	// CASetType is the JWT typ of a signed CA set; CASetClaimType is its claims' typ.
	CASetType      = "paperboat-ssh-ca-set+jwt"
	CASetClaimType = "ssh_ca_set"
	// MaxCASetLifetime bounds exp-iat. exp only gates accepting a new set: a host keeps its last written one offline.
	MaxCASetLifetime = 7 * 24 * time.Hour
	// PairingOwnerType is the JWT typ of the server's statement of which account a pairing token enrols its machine
	// into (POST /v1/machines/pairings/owner), valid for at most MaxPairingOwnerLifetime.
	PairingOwnerType        = "paperboat-pairing-owner+jwt"
	MaxPairingOwnerLifetime = 5 * time.Minute
)

// Check's errors; callers branch on them with errors.Is.
var (
	ErrInvalidClaims = errors.New("managed SSH CA set is malformed")
	ErrExpired       = errors.New("managed SSH CA set is expired or not yet valid")
)

// CASetClaims is what the server signs for one machine: the user CA keys it trusts, the principal every certificate
// must carry and the key IDs it refuses. OwnerAccountID is the account the CA keys belong to (the machine's owner): a
// host pins it from a server-authenticated source it holds itself (the enrolment JWT's account_id, the recipe
// session's account_id, GET /v1/me), so the set of a machine in another account is refused. Version grows with every
// change of keys or revocations and never goes down, so a host refuses a replayed older set (TUF: a client never
// accepts older metadata). Revocations have no count cap (6475298dd3): the server keeps a key ID only while its
// certificate is valid.
type CASetClaims struct {
	Type              string `json:"typ"`
	MachineID         string `json:"machine_id"`
	MachineGeneration uint64 `json:"machine_generation"`
	// OwnerAccountID is pinned by the host at trust time. If the machine's owner ever changes, sets for the new owner
	// are refused until an admin re-trusts the machine; until then the CA lines already written stay as they were
	// (frozen, never widened), and the certificates they admit are short-lived.
	OwnerAccountID string   `json:"owner_account_id"`
	Principal      string   `json:"principal"`
	Keys           []string `json:"keys"`
	RevokedKeyIDs  []string `json:"revoked_key_ids"`
	Version        uint64   `json:"version"`
	IssuedAt       int64    `json:"iat"`
	ExpiresAt      int64    `json:"exp"`
}

// Check validates the claims on their own: shape, bounds and the iat/exp window at now (clockleeway). The signer
// checks at iat; a host also checks the machine, generation and version it expects.
func (c CASetClaims) Check(now time.Time) error {
	if c.Type != CASetClaimType || c.MachineID == "" || c.MachineGeneration == 0 || c.Version == 0 ||
		!ValidAccountID(c.OwnerAccountID) ||
		c.Principal != "pb:"+c.MachineID || !ValidCAPrincipal(c.Principal) ||
		len(c.Keys) == 0 || len(c.Keys) > MaxUserCAs ||
		c.IssuedAt <= 0 || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > int64(MaxCASetLifetime/time.Second) {
		return ErrInvalidClaims
	}
	seen := make(map[[32]byte]bool, len(c.Keys))
	for _, raw := range c.Keys {
		// Canonical lines only (as the server stores them): no comment or line break reaches authorized_keys.
		key, err := ParsePublicKey(raw, true)
		if err != nil || key.PublicKey != raw || seen[key.Fingerprint] {
			return ErrInvalidClaims
		}
		seen[key.Fingerprint] = true
	}
	for _, id := range c.RevokedKeyIDs {
		if !ValidRevokedKeyID(id) || !strings.HasSuffix(id, ":"+c.MachineID) {
			return ErrInvalidClaims
		}
	}
	if !clockleeway.Valid(now, time.Unix(c.IssuedAt, 0), time.Unix(c.ExpiresAt, 0)) {
		return ErrExpired
	}
	return nil
}

// PairingOwnerClaims say which account a pairing token enrols its machine into: the elevated installer verifies them
// with the JWKS and pins AccountID against the CA set's owner_account_id before the token reaches the login user's
// process. TokenSHA256 (lowercase hex sha256 of the trimmed token) binds the statement to the token the caller holds.
type PairingOwnerClaims struct {
	TokenSHA256 string `json:"token_sha256"`
	AccountID   string `json:"account_id"`
	Email       string `json:"email"`
	// MachineID and MachineAccountID, once the token was used: the machine it enrolled and the account the server keeps it
	// under, whose CAs its CA sets carry. Another account than AccountID when an admin sets up a team's machine again.
	MachineID        string `json:"machine_id,omitempty"`
	MachineAccountID string `json:"machine_account_id,omitempty"`
	IssuedAt         int64  `json:"iat"`
	ExpiresAt        int64  `json:"exp"`
}

// Check validates the claims on their own and the iat/exp window at now (clockleeway).
func (c PairingOwnerClaims) Check(now time.Time) error {
	if len(c.TokenSHA256) != 64 || strings.Trim(c.TokenSHA256, "0123456789abcdef") != "" || !ValidAccountID(c.AccountID) ||
		(c.MachineID != "" || c.MachineAccountID != "") && (!ValidAccountID(c.MachineID) || !ValidAccountID(c.MachineAccountID)) ||
		c.Email == "" || len(c.Email) > 320 || strings.ContainsAny(c.Email, "\r\n\t\x00 ") ||
		c.IssuedAt <= 0 || c.ExpiresAt <= c.IssuedAt || c.ExpiresAt-c.IssuedAt > int64(MaxPairingOwnerLifetime/time.Second) {
		return ErrInvalidClaims
	}
	if !clockleeway.Valid(now, time.Unix(c.IssuedAt, 0), time.Unix(c.ExpiresAt, 0)) {
		return ErrExpired
	}
	return nil
}

// ValidAccountID is an account id a host may pin: 1-128 bytes, nothing that could break a quoted value or a line.
func ValidAccountID(value string) bool {
	return value != "" && len(value) <= 128 && !strings.ContainsAny(value, "\"\r\n\t\x00 ")
}
