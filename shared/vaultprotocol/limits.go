package vaultprotocol

import (
	"time"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
)

// FormatVersion is the version inside every ENV document that names a hybridkem public key: password vaults, team
// grants, machine deliveries and the keys of stored files. 1 used X25519 alone and is refused.
const FormatVersion = 2

const (
	// MaximumScopeBytes is all that one place (all your machines, one machine or a team) holds: its encrypted names and
	// values, each variable about 20 bytes more than its text. There is no limit on how many variables that is.
	MaximumScopeBytes = 256 << 10
	// MaximumScopeRecords follows from it, a one-letter name without a value being 20 bytes encrypted. It only sizes requests.
	MaximumScopeRecords = MaximumScopeBytes / 20
	// MaximumRecordsBytes is a full place's records in one JSON request: base64url of the ciphertext and of 1,152 bytes
	// of signed claims, signature and framing each, and 128 bytes of JSON (revision, or the replaced document's id).
	MaximumRecordsBytes = (MaximumScopeBytes+MaximumScopeRecords*1152)*4/3 + MaximumScopeRecords*128

	// WrappedKeyBytes is a 32-byte key sealed for one recipient.
	WrappedKeyBytes = hybridkem.Overhead + 32
	// MaximumVaultHeaderBytes: the sharing key and the password's and the recovery code's recipients, and the rest.
	MaximumVaultHeaderBytes = 3*hybridkem.PublicKeySize + 2048
	// MaximumPasswordVaultBytes: the keys, the header, the vault key wrapped for both credentials, signature and framing.
	MaximumPasswordVaultBytes = MaximumScopeBytes + MaximumVaultHeaderBytes + 2*WrappedKeyBytes + 256
	// MaximumDeliveryClaimsBytes and MaximumKeyDeliveryBytes bound a signed key sealed for one person or machine:
	// the recipient's public key, an issuer of 1,024 bytes and seven ids of 128.
	MaximumDeliveryClaimsBytes = hybridkem.PublicKeySize + 2304
	MaximumKeyDeliveryBytes    = MaximumDeliveryClaimsBytes + WrappedKeyBytes + 128

	// MaximumScopeEnvelopeBytes is a place's signed document: its ciphertext and 2,048 bytes of claims and signature.
	MaximumScopeEnvelopeBytes = MaximumScopeBytes + 2048

	// MaximumTeamMembers is the largest team whose key one request replaces.
	MaximumTeamMembers = 10000
	// MaximumTeamRotateBytes is TeamRotateBytes of the largest team: 88,436,501 B (~84.3 MiB).
	MaximumTeamRotateBytes = teamRotateBaseBytes + MaximumTeamMembers*teamRotateMemberBytes

	maximumIdentifierBytes = 128
	// Every field at its protocol maximum, base64url without padding, plus JSON quoting.
	teamRotateMemberBytes = (MaximumKeyDeliveryBytes*8+5)/6 + 3 + // grant_envelopes
		maximumIdentifierBytes + 3 // remove_account_ids
	teamRotateBaseBytes = (MaximumScopeEnvelopeBytes*8+5)/6 + // scope_envelope
		(MaximumPasswordVaultBytes*8+5)/6 + // vault_envelope
		MaximumRecordsBytes + // records
		4096 // field names, counters, operation id, brackets
)

// TeamRotateBytes is the largest VaultTeamRotate request, as JSON, of a team with that many members.
func TeamRotateBytes(members int) int { return teamRotateBaseBytes + members*teamRotateMemberBytes }

// UploadTime is how long a request with that many bytes of variables or keys may take to arrive: five minutes, and more for
// what does not fit into them at 0.4 Mbit/s (48 KiB a second). The largest team's new key gets 30 minutes.
func UploadTime(bytes int64) time.Duration {
	return max(5*time.Minute, time.Duration(bytes/(48<<10))*time.Second)
}
