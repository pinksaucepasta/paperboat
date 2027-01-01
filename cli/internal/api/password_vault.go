package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

type PasswordVaultHead = vaultprotocol.PasswordVaultHead

// envStateDecodeFailure owns only in-memory decoding/verification. It keeps
// original typed parser causes without exposing encrypted inputs in prose.
type envStateDecodeFailure struct {
	message string
	cause   error
}

func (failure *envStateDecodeFailure) Error() string {
	if failure == nil {
		return "server returned invalid encrypted ENV state"
	}
	return failure.message
}
func (failure *envStateDecodeFailure) Unwrap() error {
	if failure == nil {
		return nil
	}
	return failure.cause
}

// OwnsENVIntegrityFailure recognizes a direct producer-owned decode failure.
// Wrappers/joins must prove their own complete cause tree; this is not an Is scan.
func OwnsENVIntegrityFailure(err error) bool {
	failure, ok := err.(*envStateDecodeFailure)
	return ok && failure != nil && failure.cause != nil
}

func DecodePasswordVaultHead(s PasswordVaultHead) (environmente2ee.VaultHead, []byte, error) {
	invalid := &envStateDecodeFailure{message: "server returned invalid ENV vault state", cause: environmente2ee.ErrInvalid}
	if len(s.Envelope) > base64.RawURLEncoding.EncodedLen(environmente2ee.MaximumVaultBytes) {
		return environmente2ee.VaultHead{}, nil, invalid
	}
	id, err := environmente2ee.ParseDocumentID(s.DocumentID)
	if err != nil || s.Issuer == "" || s.AccountID == "" || s.Generation == 0 || s.Generation > environmente2ee.MaximumContractInteger {
		return environmente2ee.VaultHead{}, nil, invalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(s.Envelope)
	if err != nil {
		invalid.cause = err
		return environmente2ee.VaultHead{}, nil, invalid
	}
	if len(raw) == 0 || len(raw) > environmente2ee.MaximumVaultBytes || environmente2ee.DocumentID(sha256.Sum256(raw)) != id {
		return environmente2ee.VaultHead{}, nil, invalid
	}
	head := environmente2ee.VaultHead{Issuer: s.Issuer, AccountID: s.AccountID, Generation: s.Generation, ID: id}
	parsed, _, err := environmente2ee.InspectPasswordVault(raw)
	if err != nil {
		invalid.cause = err
		return environmente2ee.VaultHead{}, nil, invalid
	}
	if parsed != head {
		return environmente2ee.VaultHead{}, nil, invalid
	}
	return head, raw, nil
}

// GetPasswordVault returns the account's vault; before one exists the error is a 404 APIError.
func (c *Client) GetPasswordVault(ctx context.Context) (PasswordVaultHead, error) {
	var state struct {
		Vault *PasswordVaultHead `json:"vault"`
	}
	if err := c.passwordVaultRequest(ctx, http.MethodGet, "", nil, &state); err != nil {
		return PasswordVaultHead{}, err
	}
	if state.Vault == nil {
		return PasswordVaultHead{}, &APIError{Status: http.StatusNotFound, Code: "not_found", Message: "ENV credential vault has not been initialized."}
	}
	return checkedPasswordVault(*state.Vault)
}

// VaultPasskeyKeys returns the passkeys that open the account's vault in the console: their signed public keys.
func (c *Client) VaultPasskeyKeys(ctx context.Context) ([]environmente2ee.VaultPasskey, error) {
	var state struct {
		Passkeys []environmente2ee.VaultPasskey `json:"passkeys"`
	}
	err := c.passwordVaultRequest(ctx, http.MethodGet, "/passkey-keys", nil, &state)
	return state.Passkeys, err
}

// PutPasswordVault commits the vault's next version; passkeys are wrapped for the password it sets, when it sets one.
func (c *Client) PutPasswordVault(ctx context.Context, raw []byte, passkeys []environmente2ee.VaultPasskeyWrap) (PasswordVaultHead, error) {
	if len(raw) == 0 || len(raw) > environmente2ee.MaximumVaultBytes {
		return PasswordVaultHead{}, errors.New("invalid ENV vault envelope size")
	}
	var state PasswordVaultHead
	if err := c.passwordVaultRequest(ctx, http.MethodPut, "", struct {
		Envelope string                             `json:"envelope"`
		Passkeys []environmente2ee.VaultPasskeyWrap `json:"passkeys,omitempty"`
	}{base64.RawURLEncoding.EncodeToString(raw), passkeys}, &state); err != nil {
		return PasswordVaultHead{}, err
	}
	return checkedPasswordVault(state)
}

func (c *Client) passwordVaultRequest(ctx context.Context, method, path string, body, state any) error {
	var headers http.Header
	if err := c.doRequestMeta(ctx, method, "/v1/environment-vault"+path, body, state, environmentNoStoreRequestHeaders(nil), true, &headers); err != nil {
		return err
	}
	return validateEnvironmentNoStore(headers)
}

func checkedPasswordVault(state PasswordVaultHead) (PasswordVaultHead, error) {
	if _, _, err := DecodePasswordVaultHead(state); err != nil {
		return PasswordVaultHead{}, err
	}
	return state, nil
}

func environmentNoStoreRequestHeaders(headers http.Header) http.Header {
	if headers == nil {
		headers = make(http.Header)
	} else {
		headers = headers.Clone()
	}
	headers.Set("Accept-Encoding", "identity")
	headers.Set("Cache-Control", "no-store")
	headers.Set("Pragma", "no-cache")
	return headers
}

func validateEnvironmentNoStore(headers http.Header) error {
	for _, directive := range strings.Split(strings.ToLower(headers.Get("Cache-Control")), ",") {
		if strings.TrimSpace(directive) == "no-store" {
			return nil
		}
	}
	return errors.New("paperboat-server returned cacheable ENV data")
}
