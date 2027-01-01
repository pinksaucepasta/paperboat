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
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/endpointidentity"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/trustedkeys"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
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

type invalidResponseError struct{ Stage string }

func (e invalidResponseError) Error() string {
	return "invalid E2EE identity bootstrap response: " + e.Stage
}
func (e invalidResponseError) Unwrap() error { return ErrInvalid }

// CLIClient registers the identity of an authenticated CLI session.
type CLIClient interface {
	BootstrapE2EEFresh(context.Context, string, api.E2EEBootstrapInput) (api.E2EEBootstrapResult, error)
}

type Result struct {
	RootFingerprint        string
	CertificateFingerprint string
	Certificate            endpointidentity.Certificate
}

type CLIRequest struct {
	Store              config.ProfileStore
	Client             CLIClient
	Issuer             string
	AccountID          string
	CLIClientSessionID string
	Now                func() time.Time
}

type verifiedEnrollment struct {
	certificate            endpointidentity.Certificate
	raw                    []byte
	keyID                  string
	keyFingerprint         string
	certificateFingerprint string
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

// EnrollCLI registers an identity owned by this authenticated CLI session.
// Every machine has a distinct signing key as well as a distinct QUIC
// key; no account-wide private key exists and no other endpoint approves it.
func EnrollCLI(ctx context.Context, request CLIRequest) (Result, error) {
	if ctx == nil || request.Client == nil || request.Store.Path == "" || request.Store.Secrets == nil || !boundedID(request.AccountID) || !boundedID(request.CLIClientSessionID) {
		return Result{}, invalidResponseError{Stage: "request"}
	}
	now := serverclock.Now().UTC()
	if request.Now != nil {
		now = request.Now().UTC()
	}
	now = now.Truncate(time.Second)
	keys, err := request.Store.FreshPeerIdentityKeys(request.Issuer, request.AccountID, request.CLIClientSessionID)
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
	response, err := request.Client.BootstrapE2EEFresh(ctx, operationID, input)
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

func loadOrCreateCertificate(request CLIRequest, keys config.PeerIdentityKeys, rootPublic ed25519.PublicKey, now time.Time) (endpointidentity.Certificate, []byte, error) {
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
			if certificate.Claims.Serial >= 9007199254740991 {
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

func createPeerCertificate(request CLIRequest, keys config.PeerIdentityKeys, now time.Time) (endpointidentity.Certificate, []byte, error) {
	return createPeerCertificateWithSerial(request, keys, now, 1, nil)
}

func createPeerCertificateWithSerial(request CLIRequest, keys config.PeerIdentityKeys, now time.Time, serial uint64, previous []byte) (endpointidentity.Certificate, []byte, error) {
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
