package vaultprotocol

import "github.com/pinksaucepasta/paperboat/shared/hybridkem"

// FormatVersion is the version inside every ENV document that names a hybridkem public key: password vaults, team
// grants, machine deliveries and the keys of stored files. 1 used X25519 alone and is refused.
const FormatVersion = 2

const (
	// WrappedKeyBytes is a 32-byte key sealed for one recipient.
	WrappedKeyBytes = hybridkem.Overhead + 32
	// MaximumVaultHeaderBytes: the sharing key and the password's and the recovery code's recipients, and the rest.
	MaximumVaultHeaderBytes = 3*hybridkem.PublicKeySize + 2048
	// MaximumPasswordVaultBytes: the keys, the header, the vault key wrapped for both credentials, signature and framing.
	MaximumPasswordVaultBytes = 256<<10 + MaximumVaultHeaderBytes + 2*WrappedKeyBytes + 256
	// MaximumDeliveryClaimsBytes and MaximumKeyDeliveryBytes bound a signed key sealed for one person or machine:
	// the recipient's public key, an issuer of 1,024 bytes and seven ids of 128.
	MaximumDeliveryClaimsBytes = hybridkem.PublicKeySize + 2304
	MaximumKeyDeliveryBytes    = MaximumDeliveryClaimsBytes + WrappedKeyBytes + 128
)
