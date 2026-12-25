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

const storedManifestGrantDomain = "paperboat.files.stored-manifest-grant"

// StoredManifestGrantClaims bind a stored request's manifest key (Km, never the
// content key) to one account's ENV vault sharing key, so an unlocked console
// can read the file names and nothing else.
type StoredManifestGrantClaims struct {
	_              struct{} `cbor:",toarray"`
	Domain         string
	Version        uint64
	RequestID      string
	ManifestDigest string
	AccountID      string
	SharingPublic  []byte
	WriterPublic   []byte
}

func validStoredManifestGrantClaims(c StoredManifestGrantClaims) bool {
	digest, err := hex.DecodeString(c.ManifestDigest)
	return c.Domain == storedManifestGrantDomain && c.Version == vaultprotocol.FormatVersion &&
		validIdentifier(c.RequestID) && validIdentifier(c.AccountID) &&
		err == nil && len(digest) == 32 && hex.EncodeToString(digest) == c.ManifestDigest &&
		hybridkem.ValidPublicKey(c.SharingPublic) && len(c.WriterPublic) == ed25519.PublicKeySize
}

// SealStoredManifestGrant seals manifestKey to an account's vault sharing key,
// signed by the source machine identity (sign; WriterPublic is its key).
func SealStoredManifestGrant(ctx context.Context, c StoredManifestGrantClaims, manifestKey []byte, sign func([]byte) []byte) ([]byte, error) {
	c.Domain, c.Version = storedManifestGrantDomain, vaultprotocol.FormatVersion
	if len(manifestKey) != 32 || !validStoredManifestGrantClaims(c) {
		return nil, ErrInvalid
	}
	claims, err := encode(c)
	if err != nil {
		return nil, err
	}
	raw, err := sealVaultDeliveryWithSigner(ctx, c.Domain, claims, c.SharingPublic, manifestKey, sign)
	if err != nil {
		return nil, err
	}
	if _, err := parseVaultDelivery(raw, c.WriterPublic, c.Domain, storedfiles.MaxSealedKeyBytes); err != nil {
		return nil, err
	}
	return raw, nil
}

// OpenStoredManifestGrant authenticates the source machine and the exact
// request, digest and account before opening the grant with the account's vault
// sharing private key. authenticatedWriter is the request's source machine
// identity key as the server reports it, never taken from the envelope.
func OpenStoredManifestGrant(ctx context.Context, raw, authenticatedWriter, sharingPrivate []byte, requestID, digest, accountID string) ([]byte, error) {
	if ctx == nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e, err := parseVaultDelivery(raw, authenticatedWriter, storedManifestGrantDomain, storedfiles.MaxSealedKeyBytes)
	if err != nil {
		return nil, err
	}
	if len(e.Ciphertext) != 48 {
		return nil, ErrInvalid
	}
	var c StoredManifestGrantClaims
	if decodeCanonical(e.Claims, storedfiles.MaxSealedKeyBytes, &c) != nil || !validStoredManifestGrantClaims(c) ||
		c.RequestID != requestID || c.ManifestDigest != digest || c.AccountID != accountID ||
		!bytes.Equal(c.WriterPublic, authenticatedWriter) {
		return nil, ErrInvalid
	}
	return openSealedKey(ctx, storedManifestGrantDomain, e, sharingPrivate, c.SharingPublic)
}
