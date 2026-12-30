package environmente2ee

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// VaultPasskey is one passkey that opens the vault in the console. What a passkey's PRF extension returns gives a key pair,
// and the root of the vault's password is wrapped for it, with the wrap the password and the recovery code use for the
// vault's key. The wrap stands beside the vault, not in it: only a new password makes it stale.
type VaultPasskey struct {
	// ID is the WebAuthn credential ID, base64url as the browser writes it.
	ID         string `json:"id"`
	Name       string `json:"name"`
	Salt       []byte `json:"salt"`
	PublicKey  []byte `json:"public_key"`
	Signature  []byte `json:"signature"`
	WrappedKey []byte `json:"wrapped_key"`
}

// VaultPasskeyWrap is what the server keeps anew of a passkey when the password changes.
type VaultPasskeyWrap struct {
	ID         string `json:"id"`
	WrappedKey []byte `json:"wrapped_key"`
}

// VaultPasskeyError names a passkey whose public key the vault's writer did not sign: nothing is wrapped for it.
type VaultPasskeyError struct{ Name string }

func (e *VaultPasskeyError) Error() string {
	return "the vault passkey " + strconv.Quote(e.Name) + " failed verification"
}

const vaultPasskeyWrapInfo = "paperboat.environment.vault-passkey-key/v1"

func passkeyContext(head VaultHead, p VaultPasskey) []byte {
	raw, _ := vaultprotocol.PasskeyContext(encode, head.Issuer, head.AccountID, p.ID, p.Salt)
	return raw
}

// passkeySignatureMessage: the vault's writer signs a passkey's public key, so a new password is never wrapped for a key
// somebody else put on the server.
func passkeySignatureMessage(head VaultHead, p VaultPasskey) []byte {
	raw, _ := vaultprotocol.PasskeySignatureMessage(encode, head.Issuer, head.AccountID, p.ID, p.Salt, p.PublicKey)
	return raw
}

// passkeyWrapContext also names the password's own salt and epoch: a wrap opens one password's vault only.
func passkeyWrapContext(head VaultHead, p VaultPasskey, password VaultCredential) []byte {
	raw, _ := encode([]any{"paperboat.environment.vault-passkey-wrap", uint64(vaultprotocol.FormatVersion), passkeyContext(head, p), p.PublicKey, credentialContext(head, password)})
	return raw
}

func derivePasskey(head VaultHead, p VaultPasskey, prf []byte) (private, public []byte, err error) {
	if len(prf) != 32 || len(p.Salt) != 32 || p.ID == "" {
		return nil, nil, ErrInvalid
	}
	ikm, err := hkdf.Key(sha256.New, prf, p.Salt, string(passkeyContext(head, p))+"/hpke", 32)
	if err != nil {
		return nil, nil, err
	}
	defer clear(ikm)
	return hybridkem.DeriveKeyPair(ikm)
}

// NewVaultPasskey makes a passkey open the vault. The password proves who asks, and the wrap is opened once before it is
// returned.
func NewVaultPasskey(ctx context.Context, expected VaultHead, password, raw []byte, id string, prf []byte) (VaultPasskey, error) {
	payload, err := OpenPasswordVault(ctx, expected, password, raw)
	if err != nil {
		return VaultPasskey{}, err
	}
	defer clear(payload)
	keys, err := ParseVaultKeys(payload)
	if err != nil {
		return VaultPasskey{}, err
	}
	defer keys.Clear()
	protection, err := PasswordVaultProtection(raw)
	if err != nil {
		return VaultPasskey{}, err
	}
	p := VaultPasskey{ID: id, Salt: make([]byte, 32)}
	if _, err := rand.Read(p.Salt); err != nil {
		return VaultPasskey{}, err
	}
	private, public, err := derivePasskey(expected, p, prf)
	if err != nil {
		return VaultPasskey{}, err
	}
	clear(private)
	p.PublicKey = public
	signer := ed25519.NewKeyFromSeed(keys.WriterSeed)
	defer clear(signer)
	p.Signature = ed25519.Sign(signer, passkeySignatureMessage(expected, p))
	wrapped, err := RewrapVaultPasskeys(ctx, expected, protection, password, []VaultPasskey{p})
	if err != nil {
		return VaultPasskey{}, err
	}
	if len(wrapped) != 1 {
		return VaultPasskey{}, ErrInvalid
	}
	opened, err := OpenPasskeyVault(ctx, expected, wrapped[0], prf, raw)
	clear(opened)
	return wrapped[0], err
}

// RewrapVaultPasskeys wraps the password protection names for each passkey, without asking for any of them: a new password,
// set anywhere, keeps them. One this vault's writer did not sign ends it with a VaultPasskeyError. A removed passkey's
// signature stays valid: its removal relies on the server deleting the row.
func RewrapVaultPasskeys(ctx context.Context, head VaultHead, protection VaultProtection, password []byte, passkeys []VaultPasskey) ([]VaultPasskey, error) {
	out := make([]VaultPasskey, 0, len(passkeys))
	for _, p := range passkeys {
		if !ed25519.Verify(protection.WriterPublic, passkeySignatureMessage(head, p), p.Signature) {
			return nil, &VaultPasskeyError{Name: p.Name}
		}
	}
	if len(passkeys) == 0 {
		return out, nil
	}
	root, err := vaultRoot(ctx, protection.Password, password)
	if err != nil {
		return nil, err
	}
	defer clear(root)
	for _, p := range passkeys {
		p.WrappedKey, err = hybridkem.Seal(p.PublicKey, []byte(vaultPasskeyWrapInfo), passkeyWrapContext(head, p, protection.Password), root)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// OpenPasskeyVault opens the vault with what a passkey returned for it.
func OpenPasskeyVault(ctx context.Context, expected VaultHead, p VaultPasskey, prf, raw []byte) ([]byte, error) {
	return openCredentialVault(ctx, expected, raw, 1, func(d VaultCredential) ([]byte, error) {
		private, public, err := derivePasskey(expected, p, prf)
		if err != nil {
			return nil, err
		}
		defer clear(private)
		if !bytes.Equal(public, p.PublicKey) {
			return nil, ErrVaultUnlock
		}
		return hybridkem.Open(private, []byte(vaultPasskeyWrapInfo), passkeyWrapContext(expected, p, d), p.WrappedKey)
	})
}
