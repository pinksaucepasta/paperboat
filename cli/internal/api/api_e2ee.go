package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
)

// Me is the authenticated-user payload from GET /v1/me.
type Me struct {
	ID          string `json:"id"`
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Status      string `json:"status"`
	Role        string `json:"role"`
	// HideEmail: the console, the phone app and the menu bar show a stand-in for the address.
	HideEmail bool `json:"hide_email"`
}

type EndpointCertificateDocument struct {
	Version                int    `json:"version"`
	AccountID              string `json:"account_id"`
	KeyID                  string `json:"key_id"`
	RootFingerprint        string `json:"-"`
	EndpointID             string `json:"endpoint_id"`
	Role                   string `json:"role"`
	Generation             uint64 `json:"generation"`
	Serial                 uint64 `json:"serial"`
	IssuedAt               string `json:"issued_at"`
	ExpiresAt              string `json:"expires_at"`
	Certificate            string `json:"certificate"`
	CertificateFingerprint string `json:"certificate_fingerprint"`
}

type E2EEBootstrapInput struct {
	RootPublicKey string                      `json:"root_public_key"`
	Certificate   EndpointCertificateDocument `json:"certificate"`
}

// E2EEBootstrapResult is the result of adding one trusted endpoint signing
// key. The server returns the complete active trust set so every endpoint can
// verify certificates issued by any enrolled machine.
type E2EEBootstrapResult struct {
	KeyID       string                      `json:"key_id"`
	TrustedKeys []E2EEKey                   `json:"trusted_keys"`
	Certificate EndpointCertificateDocument `json:"certificate"`
}

// E2EEKey is public trust metadata for one independently enrolled endpoint.
// PublicKey and Fingerprint are canonical base64url and lowercase hex strings
// respectively; private key material never crosses the API boundary.
type E2EEKey struct {
	KeyID       string `json:"key_id"`
	PublicKey   string `json:"public_key"`
	Fingerprint string `json:"fingerprint"`
	Generation  uint64 `json:"generation"`
}

// PeerTransportKeySet contains currently authorized machine certificate
// signers. It is separate from the account ENV root authority.
type PeerTransportKeySet struct {
	Version     int       `json:"version"`
	TrustedKeys []E2EEKey `json:"trusted_keys"`
}

// PeerTransportKeys is the current authorized endpoint signer directory.
// These public keys grant no authority over ENV vault data.
func (c *Client) PeerTransportKeys(ctx context.Context) (PeerTransportKeySet, error) {
	var out PeerTransportKeySet
	if err := c.doChecked(ctx, http.MethodGet, "/v1/peer-keys", nil, &out); err != nil {
		return PeerTransportKeySet{}, err
	}
	return out, nil
}

func (c *Client) EndpointCertificate(ctx context.Context, endpointID string, generation uint64) (EndpointCertificateDocument, error) {
	if strings.TrimSpace(endpointID) == "" || generation == 0 {
		return EndpointCertificateDocument{}, errors.New("endpoint certificate identity is invalid")
	}
	var out EndpointCertificateDocument
	path := "/v1/endpoints/" + url.PathEscape(endpointID) + "/certificates/" + fmt.Sprintf("%d", generation)
	if err := c.doChecked(ctx, http.MethodGet, path, nil, &out); err != nil {
		return EndpointCertificateDocument{}, err
	}
	return out, nil
}

// BootstrapE2EEFresh registers public identity material owned by the current
// authenticated CLI session.
func (c *Client) BootstrapE2EEFresh(ctx context.Context, operationID string, input E2EEBootstrapInput) (E2EEBootstrapResult, error) {
	var out E2EEBootstrapResult
	headers := http.Header{"Idempotency-Key": []string{operationID}, "X-Paperboat-Fresh-Enrollment": []string{"1"}}
	if err := c.doWithHeaders(ctx, http.MethodPost, "/v1/e2ee/bootstrap", input, &out, headers); err != nil {
		return E2EEBootstrapResult{}, err
	}
	return out, nil
}
