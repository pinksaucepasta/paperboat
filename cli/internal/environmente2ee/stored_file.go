package environmente2ee

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

const storedFileKeyDomain = "paperboat.files.stored-key"

// StoredFileClaims binds a file key to its immutable manifest and one of the
// recipient's existing ENV machine keys. It does not require a vault unlock.
type StoredFileClaims struct {
	_              struct{} `cbor:",toarray"`
	Domain         string
	Version        uint64
	RequestID      string
	ManifestDigest string
	MachineID      string
	HostPublic     []byte
	WriterPublic   []byte
}

func validStoredFileClaims(c StoredFileClaims) bool {
	digest, err := hex.DecodeString(c.ManifestDigest)
	return c.Domain == storedFileKeyDomain && c.Version == vaultprotocol.FormatVersion &&
		validIdentifier(c.RequestID) && validIdentifier(c.MachineID) &&
		err == nil && len(digest) == 32 && hex.EncodeToString(digest) == c.ManifestDigest &&
		hybridkem.ValidPublicKey(c.HostPublic) && len(c.WriterPublic) == ed25519.PublicKeySize
}

// SealStoredFileKey seals a per-transfer key with the same HPKE suite as ENV
// deliveries. sign is the source machine identity's signing method; its private
// key stays with the identity owner. WriterPublic must be that identity's key.
func SealStoredFileKey(ctx context.Context, c StoredFileClaims, key []byte, sign func([]byte) []byte) ([]byte, error) {
	c.Domain, c.Version = storedFileKeyDomain, vaultprotocol.FormatVersion
	if len(key) != 32 || !validStoredFileClaims(c) {
		return nil, ErrInvalid
	}
	claims, err := encode(c)
	if err != nil {
		return nil, err
	}
	raw, err := sealVaultDeliveryWithSigner(ctx, c.Domain, claims, c.HostPublic, key, sign)
	if err != nil {
		return nil, err
	}
	// A mismatched or broken signer must fail before the sender uploads a file
	// whose key none of its recipients could authenticate.
	if _, err := parseVaultDelivery(raw, c.WriterPublic, c.Domain, storedfiles.MaxSealedKeyBytes); err != nil {
		return nil, err
	}
	return raw, nil
}

// OpenStoredFileKey authenticates the sender and exact request before opening
// the envelope with the recipient machine's ENV private key. authenticatedWriter
// comes from the authenticated source identity, never from this envelope.
func OpenStoredFileKey(ctx context.Context, raw, authenticatedWriter, hostPrivate []byte, requestID, digest, machineID string) ([]byte, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e, err := parseVaultDelivery(raw, authenticatedWriter, storedFileKeyDomain, storedfiles.MaxSealedKeyBytes)
	if err != nil {
		return nil, err
	}
	if len(e.Ciphertext) != 48 {
		return nil, ErrInvalid
	}
	var c StoredFileClaims
	if decodeCanonical(e.Claims, storedfiles.MaxSealedKeyBytes, &c) != nil || !validStoredFileClaims(c) ||
		c.RequestID != requestID || c.ManifestDigest != digest || c.MachineID != machineID ||
		!bytes.Equal(c.WriterPublic, authenticatedWriter) {
		return nil, ErrInvalid
	}
	return openSealedKey(ctx, storedFileKeyDomain, e, hostPrivate, c.HostPublic)
}

// openSealedKey opens a 32-byte key only with the private key the claims name.
func openSealedKey(ctx context.Context, domain string, e vaultDeliveryEnvelope, privateBytes, public []byte) ([]byte, error) {
	if !hybridkem.IsPair(privateBytes, public) {
		return nil, ErrInvalid
	}
	key, err := openVaultDelivery(ctx, domain, e, privateBytes)
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		clear(key)
		return nil, ErrInvalid
	}
	return key, nil
}
