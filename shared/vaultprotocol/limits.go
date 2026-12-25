package vaultprotocol

import "github.com/pinksaucepasta/paperboat/shared/hybridkem"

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
)
