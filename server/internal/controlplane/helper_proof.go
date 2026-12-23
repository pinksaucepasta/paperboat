package controlplane

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/canonicaljson"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
)

var ErrHelperProof = errors.New("helper proof is invalid")

type helperProofEnvelope struct {
	Algorithm string `json:"alg"`
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

type HelperProofClaims struct {
	HelperID      string    `json:"helper_id"`
	MachineID     string    `json:"-"`
	EnvironmentID string    `json:"environment_id"`
	OperationID   string    `json:"operation_id"`
	Method        string    `json:"method"`
	Path          string    `json:"path"`
	BodySHA256    string    `json:"body_sha256"`
	IssuedAt      time.Time `json:"issued_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	Nonce         string    `json:"nonce,omitempty"`
}

func (s *EnrollmentService) VerifyHelperRequest(ctx context.Context, identityToken string, proof []byte, method, path string, body []byte) (HelperProofClaims, error) {
	return s.verifyHelperRequest(ctx, identityToken, proof, method, path, body, 0)
}

func (s *EnrollmentService) verifyHelperRenewalRequest(ctx context.Context, proof []byte, body []byte) (HelperProofClaims, error) {
	claims, err := unverifiedHelperProofClaims(proof)
	if err != nil || claims.HelperID == "" || claims.EnvironmentID == "" {
		return HelperProofClaims{}, ErrHelperProof
	}
	helper, err := s.store.Queries().GetActiveControlHelper(ctx, dbsqlc.GetActiveControlHelperParams{ID: claims.HelperID, EnvironmentID: claims.EnvironmentID})
	if err != nil {
		return HelperProofClaims{}, machineProofLookupError(err)
	}
	if !helper.KeyThumbprint.Valid || len(helper.PublicKey) != ed25519.PublicKeySize {
		return HelperProofClaims{}, ErrHelperProof
	}
	thumbprint := sha256.Sum256(helper.PublicKey)
	if helper.KeyThumbprint.String != "sha256:"+base64.RawURLEncoding.EncodeToString(thumbprint[:]) {
		return HelperProofClaims{}, ErrHelperProof
	}
	verified, err := verifyHelperProof(ed25519.PublicKey(helper.PublicKey), proof, claims.HelperID, claims.EnvironmentID, http.MethodPost, "/v1/helper-identity-renewals", body, s.clock().UTC())
	if err != nil {
		return HelperProofClaims{}, err
	}
	return verified, s.reserveProofNonce(ctx, "helper:"+helper.ID, verified.Nonce, http.MethodPost, verified.IssuedAt, verified.ExpiresAt)
}

func (s *EnrollmentService) verifyHelperRequest(ctx context.Context, identityToken string, proof []byte, method, path string, body []byte, expiryGrace time.Duration) (HelperProofClaims, error) {
	if len(proof) == 0 || len(proof) > 16*1024 || len(body) > maxEdgeDocument {
		return HelperProofClaims{}, ErrHelperProof
	}
	now := s.clock().UTC()
	var identity mint.CredentialClaims
	var err error
	if expiryGrace > 0 {
		identity, err = s.signer.VerifyCredentialWithExpiryGrace(identityToken, s.issuer, "helper_identity", now, expiryGrace)
	} else {
		identity, err = s.signer.VerifyCredential(identityToken, s.issuer, "helper_identity", now)
	}
	if err != nil || identity.HelperID == "" || identity.MachineID == "" || identity.KeyThumbprint == "" {
		return HelperProofClaims{}, ErrHelperProof
	}
	helper, err := s.store.Queries().GetActiveControlHelper(ctx, dbsqlc.GetActiveControlHelperParams{ID: identity.HelperID, EnvironmentID: identity.EnvironmentID})
	if errors.Is(err, sql.ErrNoRows) {
		return HelperProofClaims{}, s.inactiveHelperReason(ctx, identity)
	}
	if err != nil {
		return HelperProofClaims{}, err
	}
	if !helper.KeyThumbprint.Valid || helper.KeyThumbprint.String != identity.KeyThumbprint || len(helper.PublicKey) != ed25519.PublicKeySize {
		return HelperProofClaims{}, ErrHelperProof
	}
	machine, err := s.store.Queries().GetCanonicalMachineForEnvironment(ctx, identity.EnvironmentID)
	if err != nil {
		return HelperProofClaims{}, machineProofLookupError(err)
	}
	if machine.ID != identity.MachineID {
		return HelperProofClaims{}, ErrHelperProof
	}
	verified, err := verifyHelperProof(ed25519.PublicKey(helper.PublicKey), proof, identity.HelperID, identity.EnvironmentID, method, path, body, now)
	if err != nil {
		return HelperProofClaims{}, err
	}
	if err := s.reserveProofNonce(ctx, "helper:"+helper.ID, verified.Nonce, method, verified.IssuedAt, verified.ExpiresAt); err != nil {
		return HelperProofClaims{}, err
	}
	verified.MachineID = identity.MachineID
	return verified, nil
}

// inactiveHelperReason says why a server-signed helper credential has no active helper: the machine it names was
// removed or revoked (machine_not_active, final for its clients: a machine revoke revokes its helper in the same
// transaction) or the helper alone was replaced or revoked on a live machine (helper_not_active, not final).
func (s *EnrollmentService) inactiveHelperReason(ctx context.Context, identity mint.CredentialClaims) error {
	machine, err := s.store.Queries().GetCanonicalMachineForEnvironment(ctx, identity.EnvironmentID)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (machine.ID != identity.MachineID || machine.RevokedAt.Valid) {
		return proofRejected("machine_not_active")
	}
	if err != nil {
		return err
	}
	return proofRejected("helper_not_active")
}

func (s *EnrollmentService) VerifyEnrollmentCredential(token string) (mint.CredentialClaims, error) {
	if s.signer == nil {
		return mint.CredentialClaims{}, ErrEnrollmentInvalid
	}
	return s.signer.VerifyCredential(token, s.issuer, "helper_enrollment", s.clock().UTC())
}

func verifyHelperProof(publicKey ed25519.PublicKey, encoded []byte, helperID, environmentID, method, path string, body []byte, now time.Time) (HelperProofClaims, error) {
	var envelope helperProofEnvelope
	if strictProofJSON(encoded, &envelope) != nil || envelope.Algorithm != "EdDSA" {
		return HelperProofClaims{}, ErrHelperProof
	}
	payload, err := base64url.Decode(envelope.Payload)
	if err != nil || len(payload) > 16*1024 {
		return HelperProofClaims{}, ErrHelperProof
	}
	signature, err := base64url.Decode(envelope.Signature)
	if err != nil || !ed25519.Verify(publicKey, payload, signature) {
		return HelperProofClaims{}, ErrHelperProof
	}
	var claims HelperProofClaims
	if strictProofJSON(payload, &claims) != nil {
		return HelperProofClaims{}, ErrHelperProof
	}
	bodyHash := sha256.Sum256(body)
	if claims.HelperID != helperID || claims.EnvironmentID != environmentID || len(claims.OperationID) < 8 || len(claims.OperationID) > 128 || claims.Method != strings.ToUpper(method) || claims.Path != path || claims.BodySHA256 != base64.RawURLEncoding.EncodeToString(bodyHash[:]) {
		return HelperProofClaims{}, ErrHelperProof
	}
	if err := proofWindow(claims.IssuedAt, claims.ExpiresAt, now); err != nil {
		return HelperProofClaims{}, err
	}
	return claims, nil
}

func unverifiedHelperProofClaims(encoded []byte) (HelperProofClaims, error) {
	if len(encoded) == 0 || len(encoded) > 16*1024 {
		return HelperProofClaims{}, ErrHelperProof
	}
	var envelope helperProofEnvelope
	if strictProofJSON(encoded, &envelope) != nil || envelope.Algorithm != "EdDSA" {
		return HelperProofClaims{}, ErrHelperProof
	}
	payload, err := base64url.Decode(envelope.Payload)
	if err != nil || len(payload) > 16*1024 {
		return HelperProofClaims{}, ErrHelperProof
	}
	var claims HelperProofClaims
	if strictProofJSON(payload, &claims) != nil {
		return HelperProofClaims{}, ErrHelperProof
	}
	return claims, nil
}

func strictProofJSON(data []byte, target any) error {
	if err := rejectDuplicateProofJSON(data); err != nil {
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return ErrHelperProof
	}
	return nil
}

func rejectDuplicateProofJSON(data []byte) error {
	if err := canonicaljson.RejectDuplicateFields(data); err != nil {
		return errors.Join(ErrHelperProof, err)
	}
	return nil
}

// RenewalProofHelperID is the helper a renewal proof claims to be, before any verification. It only keys the
// per-machine refusal bucket in front of renewal (httpapi): it grants nothing.
func RenewalProofHelperID(proof []byte) (string, bool) {
	claims, err := unverifiedHelperProofClaims(proof)
	if err != nil || claims.HelperID == "" || len(claims.HelperID) > 128 {
		return "", false
	}
	return claims.HelperID, true
}
