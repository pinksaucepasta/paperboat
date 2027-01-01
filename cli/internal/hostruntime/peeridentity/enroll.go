// Package peeridentity obtains and renews the certificate a machine authenticates with to other machines.
package peeridentity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	identitystore "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/identitybootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/trustedkeys"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

// StatusError is a refused peer identity request. It is ErrInvalid; Transient lets the runtime retry
// a server hiccup instead of failing the start.
type StatusError struct {
	Status int
	// Code is the server's short reason (invalid_certificate, certificate_expired, ...), empty when it sent none.
	Code string
}

func (e *StatusError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("HTTP %d (%s): %v", e.Status, e.Code, ErrInvalid)
	}
	return fmt.Sprintf("HTTP %d: %v", e.Status, ErrInvalid)
}
func (e *StatusError) Unwrap() error { return ErrInvalid }

// Transient reports a status that a later attempt can succeed past (408, 429, 5xx).
func (e *StatusError) Transient() bool { return e.Status == 408 || e.Status == 429 || e.Status >= 500 }

var (
	ErrInvalid = errors.New("machine endpoint enrollment is invalid")
	ErrPending = errors.New("machine endpoint approval is pending")
)

type CredentialSource interface {
	Token(context.Context) (string, error)
	Proof(context.Context, string, string, string, []byte) ([]byte, error)
}

type Config struct {
	ControlURL string
	StateRoot  string
	Transport  http.RoundTripper
	Timeout    time.Duration
	Clock      func() time.Time
}

type PendingError struct {
	RequestID  string
	SafetyCode string
	ExpiresAt  time.Time
}

func (e *PendingError) Error() string {
	return fmt.Sprintf("%v: compare code %s and approve request %s", ErrPending, e.SafetyCode, e.RequestID)
}

func (e *PendingError) Unwrap() error { return ErrPending }

type Client struct {
	config Config
	base   *url.URL
	http   *http.Client
	creds  CredentialSource
}

func New(config Config, credentials CredentialSource) (*Client, error) {
	base, err := url.Parse(strings.TrimSpace(config.ControlURL))
	if err != nil || base.Scheme != "https" || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || config.StateRoot == "" || credentials == nil {
		return nil, ErrInvalid
	}
	if config.Timeout <= 0 || config.Timeout > 30*time.Second {
		config.Timeout = 15 * time.Second
	}
	if config.Clock == nil {
		config.Clock = func() time.Time { return serverclock.Now().UTC() }
	}
	return &Client{config: config, base: base, creds: credentials, http: &http.Client{Transport: errorreport.TransportOperation(config.Transport, base.String(), "peer_identity"), Timeout: config.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return ErrInvalid }}}, nil
}

func (c *Client) Ensure(ctx context.Context) error {
	store, err := identitystore.Open(identitystore.Config{StateRoot: c.config.StateRoot})
	if err != nil {
		return err
	}
	endpoint, err := store.PeerEndpoint()
	if err != nil {
		return err
	}
	registration, err := store.Registration()
	if err != nil || registration.InstallationGeneration < 1 || uint64(registration.InstallationGeneration) != endpoint.Generation {
		return fmt.Errorf("local machine endpoint generation: %w", ErrInvalid)
	}
	now := c.config.Clock().UTC().Truncate(time.Second)
	quicPublic := endpoint.QUICPublicKey()
	serial, registering, err := nextCertificate(endpoint, registration, now)
	if err != nil {
		return err
	}
	var status int
	if registering {
		if registration.AccountID == "" || len(endpoint.QUICPrivateKey) == 0 {
			return fmt.Errorf("machine endpoint identity: %w", ErrInvalid)
		}
		issuedAt := now.Add(-identitybootstrap.CertificateClockSkew)
		expiresAt := now.Add(identitybootstrap.CertificateLifetime)
		certificate, signErr := endpointidentity.Sign(endpoint.QUICPrivateKey, endpointidentity.Claims{
			AccountID: registration.AccountID, Role: endpointidentity.RoleMachine,
			EndpointID:    registration.MachineID,
			QUICPublicKey: quicPublic, Generation: endpoint.Generation, Serial: serial,
			IssuedAt: issuedAt, ExpiresAt: expiresAt,
		})
		if signErr != nil {
			return fmt.Errorf("sign machine endpoint identity: %w", signErr)
		}
		raw, marshalErr := certificate.MarshalBinary()
		if marshalErr != nil {
			return fmt.Errorf("encode machine endpoint identity: %w", marshalErr)
		}
		requestOperation := operationID("op_peer_machine_request_", registration.MachineID, endpoint.Generation, raw, nil)
		requestBody, _ := json.Marshal(struct {
			OperationID string `json:"operation_id"`
			Generation  uint64 `json:"generation"`
			Certificate string `json:"certificate"`
		}{requestOperation, endpoint.Generation, base64.RawURLEncoding.EncodeToString(raw)})
		var registered api.EndpointCertificateDocument
		status, err = c.post(ctx, "/v1/machine-peer-identity", requestOperation, requestBody, &registered)
		if err != nil && status != http.StatusConflict {
			return fmt.Errorf("register machine endpoint: %w", err)
		}
		if err == nil && (status != http.StatusCreated || registered.Certificate != base64.RawURLEncoding.EncodeToString(raw) || registered.AccountID != registration.AccountID || registered.EndpointID != registration.MachineID || registered.Generation != endpoint.Generation || registered.Role != "machine") {
			return fmt.Errorf("machine endpoint registration response: %w", ErrInvalid)
		}
		clear(raw)
	}
	statusOperation := operationID("op_peer_machine_status_", registration.MachineID, endpoint.Generation, nil, nil)
	statusBody, _ := json.Marshal(struct {
		OperationID string `json:"operation_id"`
		Generation  uint64 `json:"generation"`
	}{statusOperation, endpoint.Generation})
	var approved struct {
		State       string                          `json:"state"`
		TrustedKeys []api.E2EEKey                   `json:"trusted_keys"`
		Certificate api.EndpointCertificateDocument `json:"certificate"`
	}
	status, err = c.post(ctx, "/v1/machine-peer-identity/status", statusOperation, statusBody, &approved)
	if err != nil {
		return fmt.Errorf("check machine endpoint approval: %w", err)
	}
	if status == http.StatusAccepted && approved.State == "pending" {
		if !registering {
			return ErrInvalid
		}
		return ErrPending
	}
	trusted, trustedErr := trustedkeys.FromAPI(approved.TrustedKeys)
	if trustedErr != nil {
		return fmt.Errorf("machine endpoint trusted roots: %w", ErrInvalid)
	}
	defer trustedkeys.Clear(trusted)
	key, keyOK := endpointidentity.TrustedKeyFor(trusted, approved.Certificate.KeyID)
	certificate, certificateErr := base64url.Decode(approved.Certificate.Certificate)
	issuedAt, issuedErr := parseCanonicalTime(approved.Certificate.IssuedAt)
	expiresAt, expiresErr := parseCanonicalTime(approved.Certificate.ExpiresAt)
	certificateFingerprint, fingerprintErr := decodeFingerprint(approved.Certificate.CertificateFingerprint)
	verified, verifyErr := endpointidentity.VerifyWithTrustedKey(certificate, approved.Certificate.KeyID, trusted, endpointidentity.Expected{Role: endpointidentity.RoleMachine, EndpointID: registration.MachineID, Generation: endpoint.Generation}, c.config.Clock().UTC())
	if status != http.StatusOK || approved.State != "approved" || !keyOK || certificateErr != nil || len(certificate) == 0 || base64.RawURLEncoding.EncodeToString(certificate) != approved.Certificate.Certificate || issuedErr != nil || expiresErr != nil || fingerprintErr != nil || certificateFingerprint != sha256.Sum256(certificate) || verifyErr != nil || approved.Certificate.Version != 1 || approved.Certificate.AccountID != registration.AccountID || approved.Certificate.AccountID != verified.Claims.AccountID || approved.Certificate.KeyID != key.KeyID || !bytes.Equal(key.PublicKey, quicPublic) || approved.Certificate.EndpointID != verified.Claims.EndpointID || approved.Certificate.Role != "machine" || approved.Certificate.Generation != verified.Claims.Generation || approved.Certificate.Serial != verified.Claims.Serial || issuedAt != verified.Claims.IssuedAt || expiresAt != verified.Claims.ExpiresAt {
		clear(certificate)
		return fmt.Errorf("approved machine endpoint certificate: %w", ErrInvalid)
	}
	if !registering && !bytes.Equal(endpoint.Certificate, certificate) {
		clear(certificate)
		return ErrInvalid
	}
	// Retain the complete authenticated account root set. The endpoint
	// certificate may be issued by one account root while ENV authority
	// documents are signed by another root in that same approved set.
	return store.SavePeerEndpointCertificateWithTrustedKeys(key.PublicKey, trusted, certificate, c.config.Clock().UTC())
}

// nextCertificate says whether the stored endpoint certificate must be (re)registered and the serial the new one takes:
// registering when none is stored, it is not this machine's own, or it is due for renewal.
func nextCertificate(endpoint identitystore.PeerEndpoint, registration identitystore.Registration, now time.Time) (serial uint64, registering bool, err error) {
	if len(endpoint.Certificate) == 0 {
		return 1, true, nil
	}
	previous, parseErr := endpointidentity.Parse(endpoint.Certificate)
	if parseErr != nil || previous.Claims.Serial == ^uint64(0) {
		return 0, false, fmt.Errorf("machine endpoint certificate: %w", ErrInvalid)
	}
	// Previously approved certificates may still be signed by an old
	// account key. Renew them with this machine's existing endpoint key;
	// expiry alone would leave an installed machine unable to restart.
	_, ownCertificateErr := endpointidentity.Verify(endpoint.Certificate, endpoint.QUICPublicKey(), endpointidentity.Expected{AccountID: registration.AccountID, Role: endpointidentity.RoleMachine, EndpointID: registration.MachineID, Generation: endpoint.Generation}, now)
	if !previous.Claims.ExpiresAt.After(now.Add(identitybootstrap.CertificateRenewBefore)) || ownCertificateErr != nil {
		return previous.Claims.Serial + 1, true, nil
	}
	return 1, false, nil
}

// CertificateCurrent reports that the stored endpoint certificate is this machine's own and not due for renewal, so
// the host can start serving from it without asking Paperboat (Ensure keeps refreshing it in the background).
func (c *Client) CertificateCurrent() bool {
	store, err := identitystore.Open(identitystore.Config{StateRoot: c.config.StateRoot})
	if err != nil {
		return false
	}
	endpoint, endpointErr := store.PeerEndpoint()
	registration, registrationErr := store.Registration()
	if endpointErr != nil || registrationErr != nil || registration.InstallationGeneration < 1 || uint64(registration.InstallationGeneration) != endpoint.Generation {
		return false
	}
	_, registering, err := nextCertificate(endpoint, registration, c.config.Clock().UTC().Truncate(time.Second))
	return err == nil && !registering
}

func parseCanonicalTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil || parsed.Nanosecond() != 0 || parsed.UTC().Format(time.RFC3339) != value {
		return time.Time{}, ErrInvalid
	}
	return parsed, nil
}

func decodeFingerprint(value string) ([sha256.Size]byte, error) {
	var result [sha256.Size]byte
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != len(result) || hex.EncodeToString(decoded) != value {
		return result, ErrInvalid
	}
	copy(result[:], decoded)
	return result, nil
}

func (c *Client) post(ctx context.Context, path, operationID string, body []byte, out any) (int, error) {
	token, err := c.creds.Token(ctx)
	if err != nil {
		return 0, err
	}
	proof, err := c.creds.Proof(ctx, operationID, http.MethodPost, path, body)
	if err != nil {
		return 0, err
	}
	endpoint := c.base.ResolveReference(&url.URL{Path: path})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString(proof))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusAccepted && response.StatusCode != http.StatusCreated {
		return response.StatusCode, &StatusError{Status: response.StatusCode, Code: serverErrorCode(io.LimitReader(response.Body, 32<<10))}
	}
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	// The approval response carries the whole account trust set.
	decoder := json.NewDecoder(io.LimitReader(response.Body, endpointidentity.MaxTrustedKeySetBytes+32<<10))
	if decoder.Decode(&envelope) != nil || decoder.Decode(&struct{}{}) != io.EOF || len(envelope.Data) == 0 || json.Unmarshal(envelope.Data, out) != nil {
		return response.StatusCode, fmt.Errorf("HTTP %d response format: %w", response.StatusCode, ErrInvalid)
	}
	return response.StatusCode, nil
}

func operationID(prefix, endpointID string, generation uint64, first, second []byte) string {
	h := sha256.New()
	h.Write([]byte(endpointID))
	var generationBytes [8]byte
	binary.BigEndian.PutUint64(generationBytes[:], generation)
	h.Write(generationBytes[:])
	h.Write(first)
	h.Write(second)
	return prefix + hex.EncodeToString(h.Sum(nil)[:16])
}

// serverErrorCode reads the reason code of the server's error body ({"error":{"code":"..."}}); anything that is not
// a short lowercase slug is dropped, so a hostile or garbled body never reaches an error message.
func serverErrorCode(body io.Reader) string {
	var document struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	data, err := io.ReadAll(body)
	if err != nil || json.Unmarshal(data, &document) != nil {
		return ""
	}
	code := document.Error.Code
	if code == "" || len(code) > 64 {
		return ""
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && r != '_' {
			return ""
		}
	}
	return code
}
