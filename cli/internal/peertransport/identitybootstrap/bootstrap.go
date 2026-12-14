// Package identitybootstrap creates and registers machine-owned CLI identities.
package identitybootstrap

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/trustedkeys"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"github.com/pinksaucepasta/paperboat/shared/peertransport/endpointidentity"
)

const (
	// The values live in shared/peeridentity, which the server's acceptance check uses too.
	CertificateLifetime    = wire.CertificateLifetime
	CertificateRenewBefore = 7 * 24 * time.Hour
	// New endpoint certificates are backdated by the contract's bounded clock skew so a client whose wall clock
	// is slightly ahead of the control plane can enroll; expiry stays anchored to the client's time, with the
	// matching margin under the server's cap (see wire.CertificateLifetime).
	CertificateClockSkew = wire.ClockSkewAllowance
)

var ErrInvalid = errors.New("invalid E2EE identity bootstrap")
var ErrPairingRequired = errors.New("this account already has an E2EE root; approval from a paired CLI or a recovery key is required")
var ErrEnrollmentExpired = errors.New("CLI endpoint enrollment request expired before approval")
var ErrEstablishedRootUnavailable = errors.New("this account has established E2EE state, but its server root is unavailable; explicit recovery is required")

type invalidResponseError struct{ Stage string }

func (e invalidResponseError) Error() string {
	return "invalid E2EE identity bootstrap response: " + e.Stage
}
func (e invalidResponseError) Unwrap() error { return ErrInvalid }

type Client interface {
	E2EERoot(context.Context) (api.E2EERoot, error)
	BootstrapE2EE(context.Context, string, api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error)
}

type FreshClient interface {
	BootstrapE2EEFresh(context.Context, string, api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error)
}

// ExistingRootClient is the small control-plane surface needed to enroll a
// new CLI endpoint without ever possessing the account root private key.
type ExistingRootClient interface {
	E2EERoot(context.Context) (api.E2EERoot, error)
	RequestCLIEndpoint(context.Context, api.CLIEndpointRequestInput) (api.PendingEndpointIdentity, error)
	EndpointCertificate(context.Context, string, uint64) (api.EndpointCertificateDocument, error)
}

// CLIClient is the complete control-plane surface used when a CLI session is
// being enrolled. A first account bootstraps its root; an existing account
// requests an endpoint certificate from a paired verifier.
type CLIClient interface {
	Client
	FreshClient
	ExistingRootClient
}

type Request struct {
	Store                config.ProfileStore
	Client               Client
	Issuer               string
	AccountID            string
	CLIClientSessionID   string
	Now                  func() time.Time
	AllowRootReplacement bool
}

type Result struct {
	RootFingerprint        string
	CertificateFingerprint string
	Certificate            endpointidentity.Certificate
}

type ExistingRootRequest struct {
	Store              config.ProfileStore
	Client             ExistingRootClient
	Issuer             string
	AccountID          string
	CLIClientSessionID string
	Now                func() time.Time
	PollInterval       time.Duration
	Timeout            time.Duration
}

type CLIRequest struct {
	Store              config.ProfileStore
	Client             CLIClient
	Issuer             string
	AccountID          string
	CLIClientSessionID string
	Now                func() time.Time
	PollInterval       time.Duration
	Timeout            time.Duration
	Fresh              bool
}

// EnrollCLI registers an identity owned by this authenticated CLI session.
// Every machine has a distinct signing key as well as a distinct QUIC
// keys; enrollment never loads an account-wide private key or waits for an
// existing endpoint to approve the new machine.
func EnrollCLI(ctx context.Context, request CLIRequest) (Result, error) {
	return Bootstrap(ctx, Request{
		Store: request.Store, Client: request.Client, Issuer: request.Issuer,
		AccountID: request.AccountID, CLIClientSessionID: request.CLIClientSessionID,
		Now: request.Now, AllowRootReplacement: true,
	})
}

type verifiedEnrollment struct {
	certificate            endpointidentity.Certificate
	raw                    []byte
	keyID                  string
	keyFingerprint         string
	certificateFingerprint string
}

func validateRemoteRoot(root api.E2EERoot) ([]endpointidentity.TrustedKey, error) {
	keys, err := trustedkeys.Root(root)
	if err != nil {
		return nil, ErrInvalid
	}
	return keys, nil
}

func verifyEnrolledCLI(document api.EndpointCertificateDocument, trusted []endpointidentity.TrustedKey, accountID, endpointID string, keys config.PeerIdentityKeys, now time.Time) (verifiedEnrollment, error) {
	key, ok := endpointidentity.TrustedKeyFor(trusted, document.KeyID)
	if !ok {
		return verifiedEnrollment{}, ErrInvalid
	}
	raw, err := base64url.Decode(document.Certificate)
	certificateFingerprint := sha256.Sum256(raw)
	quicPublic, ok := keys.QUICPrivate.Public().(ed25519.PublicKey)
	if !ok {
		clear(raw)
		return verifiedEnrollment{}, ErrInvalid
	}
	certificate, verifyErr := endpointidentity.Verify(raw, key.PublicKey, endpointidentity.Expected{AccountID: accountID, Role: endpointidentity.RoleCLI, EndpointID: endpointID, Generation: 1}, now)
	if err != nil || len(raw) == 0 || base64.RawURLEncoding.EncodeToString(raw) != document.Certificate || verifyErr != nil || document.Version != 1 || document.AccountID != accountID || document.KeyID != key.KeyID || document.EndpointID != endpointID || document.Role != "cli" || document.Generation != 1 || document.Serial != certificate.Claims.Serial || document.IssuedAt != certificate.Claims.IssuedAt.Format(time.RFC3339) || document.ExpiresAt != certificate.Claims.ExpiresAt.Format(time.RFC3339) || document.CertificateFingerprint != hex.EncodeToString(certificateFingerprint[:]) || !bytes.Equal(certificate.Claims.QUICPublicKey, quicPublic) {
		clear(raw)
		return verifiedEnrollment{}, ErrInvalid
	}
	return verifiedEnrollment{certificate: certificate, raw: raw, keyID: key.KeyID, keyFingerprint: trustedkeys.FingerprintString(key), certificateFingerprint: document.CertificateFingerprint}, nil
}

func Bootstrap(ctx context.Context, request Request) (Result, error) {
	if ctx == nil || request.Client == nil || request.Store.Path == "" || request.Store.Secrets == nil || !boundedID(request.AccountID) || !boundedID(request.CLIClientSessionID) {
		return Result{}, invalidResponseError{Stage: "request"}
	}
	now := serverclock.Now().UTC()
	if request.Now != nil {
		now = request.Now().UTC()
	}
	now = now.Truncate(time.Second)
	var remoteRoot api.E2EERoot
	var rootExists bool
	if !request.AllowRootReplacement {
		var rootErr error
		remoteRoot, rootErr = request.Client.E2EERoot(ctx)
		rootExists = rootErr == nil
		if rootErr != nil && !api.IsNotFound(rootErr) {
			return Result{}, rootErr
		}
	}
	var keys config.PeerIdentityKeys
	var err error
	if request.AllowRootReplacement {
		keys, err = request.Store.FreshPeerIdentityKeys(request.Issuer, request.AccountID, request.CLIClientSessionID)
	} else if rootExists {
		keys, err = request.Store.PeerIdentityKeysForExistingRoot(request.Issuer, request.AccountID, request.CLIClientSessionID)
		if errors.Is(err, config.ErrSecretNotFound) {
			return Result{}, ErrPairingRequired
		}
	} else {
		keys, err = request.Store.PeerIdentityKeys(request.Issuer, request.AccountID, request.CLIClientSessionID)
	}
	if err != nil {
		return Result{}, err
	}
	defer clearKeys(&keys)
	rootPublic, ok := keys.RootPrivate.Public().(ed25519.PublicKey)
	if !ok || len(rootPublic) != ed25519.PublicKeySize {
		return Result{}, invalidResponseError{Stage: "local_signing_key"}
	}
	keyFingerprint := sha256.Sum256(rootPublic)
	keyID := "aek_" + hex.EncodeToString(keyFingerprint[:])
	if rootExists && !request.AllowRootReplacement {
		trusted, trustedErr := validateRemoteRoot(remoteRoot)
		if trustedErr != nil {
			return Result{}, ErrInvalid
		}
		_, trustedOK := trustedkeys.ByPublic(trusted, rootPublic)
		trustedkeys.Clear(trusted)
		if !trustedOK {
			return Result{}, ErrInvalid
		}
	}
	certificate, raw, err := loadOrCreateCertificate(request, keys, rootPublic, now)
	if err != nil {
		var detailed invalidResponseError
		if errors.As(err, &detailed) {
			return Result{}, err
		}
		if errors.Is(err, ErrInvalid) {
			return Result{}, invalidResponseError{Stage: "local_certificate"}
		}
		return Result{}, err
	}
	certificateFingerprint := sha256.Sum256(raw)
	operationID := "op_peer_bootstrap_" + hex.EncodeToString(certificateFingerprint[:16])
	document := api.EndpointCertificateDocument{Version: 1, AccountID: request.AccountID, KeyID: keyID, EndpointID: request.CLIClientSessionID, Role: "cli", Generation: certificate.Claims.Generation, Serial: certificate.Claims.Serial, IssuedAt: certificate.Claims.IssuedAt.Format(time.RFC3339), ExpiresAt: certificate.Claims.ExpiresAt.Format(time.RFC3339), Certificate: base64.RawURLEncoding.EncodeToString(raw), CertificateFingerprint: hex.EncodeToString(certificateFingerprint[:])}
	input := api.E2EEBootstrapInput{RootPublicKey: base64.RawURLEncoding.EncodeToString(rootPublic), Certificate: document}
	var response api.E2EEBootstrapResult
	if request.AllowRootReplacement {
		fresh, ok := request.Client.(FreshClient)
		if !ok {
			return Result{}, invalidResponseError{Stage: "machine_enrollment_client"}
		}
		response, err = fresh.BootstrapE2EEFresh(ctx, operationID, input)
	} else {
		response, err = request.Client.BootstrapE2EE(ctx, operationID, input)
	}
	if err != nil {
		return Result{}, err
	}
	trusted, trustedErr := trustedkeys.Bootstrap(response)
	if trustedErr != nil && len(response.TrustedKeys) == 0 && response.KeyID == keyID {
		trusted = []endpointidentity.TrustedKey{{KeyID: keyID, PublicKey: append(ed25519.PublicKey(nil), rootPublic...), Fingerprint: keyFingerprint, Generation: 1}}
		trustedErr = nil
	}
	if trustedErr != nil {
		return Result{}, invalidResponseError{Stage: "trusted_keys"}
	}
	if response.KeyID != keyID {
		return Result{}, invalidResponseError{Stage: "key_id"}
	}
	if !sameEndpointCertificateDocument(response.Certificate, document) {
		return Result{}, invalidResponseError{Stage: "certificate_document"}
	}
	defer trustedkeys.Clear(trusted)
	if _, ok := trustedkeys.ByPublic(trusted, rootPublic); !ok {
		return Result{}, invalidResponseError{Stage: "new_key_missing"}
	}
	if _, err := verifyEnrolledCLI(response.Certificate, trusted, request.AccountID, request.CLIClientSessionID, keys, now); err != nil {
		if errors.Is(err, ErrInvalid) {
			return Result{}, invalidResponseError{Stage: "certificate_verification"}
		}
		return Result{}, err
	}
	if err := request.Store.SavePeerMachineSigningPublic(request.Issuer, request.AccountID, rootPublic); err != nil {
		return Result{}, err
	}
	if _, err := request.Store.SavePeerCertificate(request.Issuer, request.CLIClientSessionID, raw); err != nil {
		return Result{}, err
	}
	return Result{RootFingerprint: hex.EncodeToString(keyFingerprint[:]), CertificateFingerprint: document.CertificateFingerprint, Certificate: certificate}, nil
}

// Compare the canonical wire fields explicitly. Struct equality is unsuitable
// here because EndpointCertificateDocument also carries compatibility-only
// fields that are intentionally omitted by the v1 server response.
func sameEndpointCertificateDocument(left, right api.EndpointCertificateDocument) bool {
	return left.Version == right.Version && left.AccountID == right.AccountID &&
		left.KeyID == right.KeyID && left.EndpointID == right.EndpointID &&
		left.Role == right.Role && left.Generation == right.Generation &&
		left.Serial == right.Serial && left.IssuedAt == right.IssuedAt &&
		left.ExpiresAt == right.ExpiresAt && left.Certificate == right.Certificate &&
		left.CertificateFingerprint == right.CertificateFingerprint
}

func loadOrCreateCertificate(request Request, keys config.PeerIdentityKeys, rootPublic ed25519.PublicKey, now time.Time) (endpointidentity.Certificate, []byte, error) {
	state, err := request.Store.LoadPeerCertificate(request.Issuer, request.CLIClientSessionID)
	if err == nil {
		parsed, parseErr := endpointidentity.Parse(state.Raw)
		if parseErr != nil {
			clear(state.Raw)
			return endpointidentity.Certificate{}, nil, invalidResponseError{Stage: "local_certificate_encoding"}
		}
		certificate, verifyErr := endpointidentity.Verify(state.Raw, rootPublic, endpointidentity.Expected{AccountID: request.AccountID, Role: endpointidentity.RoleCLI, EndpointID: request.CLIClientSessionID, Generation: 1}, parsed.Claims.IssuedAt)
		if verifyErr != nil {
			clear(state.Raw)
			return endpointidentity.Certificate{}, nil, invalidResponseError{Stage: "local_certificate_signature"}
		}
		if !bytes.Equal(certificate.Claims.QUICPublicKey, keys.QUICPrivate.Public().(ed25519.PublicKey)) {
			clear(state.Raw)
			return endpointidentity.Certificate{}, nil, invalidResponseError{Stage: "local_certificate_quic_key"}
		}
		if !now.Add(CertificateRenewBefore).Before(certificate.Claims.ExpiresAt) {
			if !request.AllowRootReplacement || certificate.Claims.Serial >= 9007199254740991 {
				clear(state.Raw)
				return endpointidentity.Certificate{}, nil, invalidResponseError{Stage: "local_certificate_expired"}
			}
			renewed, raw, renewErr := createPeerCertificateWithSerial(request, keys, now, certificate.Claims.Serial+1, state.Raw)
			clear(state.Raw)
			return renewed, raw, renewErr
		}
		return certificate, state.Raw, nil
	}
	if !errors.Is(err, config.ErrSecretNotFound) {
		return endpointidentity.Certificate{}, nil, err
	}
	return createPeerCertificate(request, keys, now)
}

func createPeerCertificate(request Request, keys config.PeerIdentityKeys, now time.Time) (endpointidentity.Certificate, []byte, error) {
	return createPeerCertificateWithSerial(request, keys, now, 1, nil)
}

func createPeerCertificateWithSerial(request Request, keys config.PeerIdentityKeys, now time.Time, serial uint64, previous []byte) (endpointidentity.Certificate, []byte, error) {
	quicPublic := keys.QUICPrivate.Public().(ed25519.PublicKey)
	certificate, err := endpointidentity.Sign(keys.RootPrivate, endpointidentity.Claims{AccountID: request.AccountID, Role: endpointidentity.RoleCLI, EndpointID: request.CLIClientSessionID, QUICPublicKey: quicPublic, Generation: 1, Serial: serial, IssuedAt: now.Add(-CertificateClockSkew), ExpiresAt: now.Add(CertificateLifetime)})
	if err != nil {
		return endpointidentity.Certificate{}, nil, err
	}
	raw, err := certificate.MarshalBinary()
	if err != nil {
		return endpointidentity.Certificate{}, nil, err
	}
	if previous != nil {
		err = request.Store.ReplacePeerCertificate(request.Issuer, request.CLIClientSessionID, previous, raw)
	} else {
		_, err = request.Store.SavePeerCertificate(request.Issuer, request.CLIClientSessionID, raw)
	}
	if err != nil {
		clear(raw)
		return endpointidentity.Certificate{}, nil, err
	}
	return certificate, raw, nil
}

func boundedID(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for _, character := range value {
		if character == 0 || character == '\r' || character == '\n' || character == ' ' {
			return false
		}
	}
	return true
}

func clearKeys(keys *config.PeerIdentityKeys) {
	if keys == nil {
		return
	}
	clear(keys.RootPrivate)
	clear(keys.QUICPrivate)
	*keys = config.PeerIdentityKeys{}
}
