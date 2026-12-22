// Package peeridentity registers and resolves the signing identity of a machine's endpoint. A machine
// registers one signing key, proven with its machine-control credential or bootstrapped for the
// authenticated CLI, and later transport requests are checked against the keys of currently authorized
// endpoints only. No other endpoint signs or approves a machine's transport identity.
package peeridentity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

type SQLRepository struct {
	store *db.DB
	audit *audit.Writer
}

// Bootstrap registers one signing key for the authenticated CLI session. An active session is already the
// result of account authentication and any required setup approval.
func (r *SQLRepository) Bootstrap(ctx context.Context, operationID, userID, cliSessionID string, rootPublic ed25519.PublicKey, proposed wire.Certificate, now time.Time) (wire.Certificate, error) {
	if r == nil || ctx == nil || now.IsZero() || len(operationID) < 16 || len(operationID) > 256 || !wire.ValidIdentifier(userID) || !wire.ValidIdentifier(cliSessionID) || len(rootPublic) != ed25519.PublicKeySize || proposed.Role != wire.RoleCLI || proposed.EndpointID != cliSessionID || proposed.AccountID != userID {
		return wire.Certificate{}, wire.ErrInvalid
	}
	rootFingerprint := sha256.Sum256(rootPublic)
	if proposed.RootFingerprint != rootFingerprint {
		return wire.Certificate{}, wire.ErrIdentity
	}
	var result wire.Certificate
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		if _, err := q.GetMachineEnrollmentClientSession(ctx, dbsqlc.GetMachineEnrollmentClientSessionParams{ID: cliSessionID, UserID: userID}); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrConflict
			}
			return err
		}
		var err error
		result, err = r.registerTx(ctx, tx, operationID, userID, proposed, rootPublic, now)
		return err
	})
	return result, err
}

func NewSQLRepository(store *db.DB, writer *audit.Writer) (*SQLRepository, error) {
	if store == nil || writer == nil {
		return nil, wire.ErrInvalid
	}
	return &SQLRepository{store: store, audit: writer}, nil
}

// ResolveTransportKeys returns only signers of currently authorized endpoint
// certificates. ENV authority is intentionally separate from this list.
func (r *SQLRepository) ResolveTransportKeys(ctx context.Context, userID string, now time.Time) (AccountRoot, error) {
	if r == nil || ctx == nil || !wire.ValidIdentifier(userID) || now.IsZero() {
		return AccountRoot{}, wire.ErrInvalid
	}
	rows, err := r.store.Queries().ListActivePeerTransportSigners(ctx, dbsqlc.ListActivePeerTransportSignersParams{UserID: userID, Now: now})
	if err != nil {
		return AccountRoot{}, err
	}
	if len(rows) == 0 {
		return AccountRoot{}, ErrUnavailable
	}
	keys := make([]AccountKey, 0, len(rows))
	for _, row := range rows {
		if len(row.SignerPublicKey) != ed25519.PublicKeySize {
			return AccountRoot{}, ErrConflict
		}
		fingerprint := sha256.Sum256(row.SignerPublicKey)
		if row.KeyID != keyIDForFingerprint(fingerprint) {
			return AccountRoot{}, ErrConflict
		}
		keys = append(keys, AccountKey{KeyID: row.KeyID, PublicKey: append(ed25519.PublicKey(nil), row.SignerPublicKey...), Fingerprint: fingerprint, Generation: 1})
	}
	return AccountRoot{Keys: keys}, nil
}

func (r *SQLRepository) MachineTransportSigner(ctx context.Context, userID, machineID string, now time.Time) (AccountKey, error) {
	if r == nil || ctx == nil || !wire.ValidIdentifier(userID) || !wire.ValidIdentifier(machineID) || now.IsZero() {
		return AccountKey{}, wire.ErrInvalid
	}
	var keyID string
	var public []byte
	err := r.store.SQL().QueryRowContext(ctx, `SELECT c.key_id,c.signer_public_key
		FROM paperboat.peer_endpoint_certificates c
		JOIN paperboat.user_machines m ON m.id=c.endpoint_id AND m.user_id=c.user_id AND m.installation_generation=c.generation
		JOIN paperboat.users u ON u.id=m.user_id AND u.status='active'
		JOIN paperboat.control_environments e ON e.id=m.environment_id AND e.owner_user_id=m.user_id AND e.desired_state='active' AND e.revoked_at IS NULL
		WHERE c.user_id=$1 AND c.endpoint_id=$2 AND c.role='machine' AND c.revoked_at IS NULL AND c.issued_at<=$3 AND c.expires_at>$3
		AND m.state IN ('online','offline') AND m.seat_state='occupied'
		AND m.revoked_at IS NULL AND m.deleted_at IS NULL`, userID, machineID, now.UTC()).Scan(&keyID, &public)
	if errors.Is(err, sql.ErrNoRows) {
		return AccountKey{}, ErrUnavailable
	}
	if err != nil {
		return AccountKey{}, err
	}
	if len(public) != ed25519.PublicKeySize {
		return AccountKey{}, ErrConflict
	}
	fingerprint := sha256.Sum256(public)
	if keyID != keyIDForFingerprint(fingerprint) {
		return AccountKey{}, ErrConflict
	}
	return AccountKey{KeyID: keyID, PublicKey: append(ed25519.PublicKey(nil), public...), Fingerprint: fingerprint, Generation: 1}, nil
}

// RegisterMachine commits the key proven by the machine-control credential and
// the endpoint's self-signature in the same transaction as the certificate.
// No other endpoint signs or approves this machine's transport identity.
func (r *SQLRepository) RegisterMachine(ctx context.Context, request MachineRegistrationRequest, proposed wire.Certificate) (wire.Certificate, error) {
	if r == nil || ctx == nil || proposed.AccountID != request.UserID || proposed.EndpointID != request.MachineID ||
		proposed.Role != wire.RoleMachine || proposed.Generation != request.Generation ||
		proposed.Fingerprint != sha256.Sum256(request.Certificate) || !bytes.Equal(proposed.Raw, request.Certificate) {
		return wire.Certificate{}, wire.ErrInvalid
	}
	var result wire.Certificate
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := tx.Queries().GetMachineForPeerEnrollment(ctx, dbsqlc.GetMachineForPeerEnrollmentParams{
			MachineID: request.MachineID, UserID: request.UserID, InstallationGeneration: int64(request.Generation),
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		result, err = r.registerTx(ctx, tx, request.OperationID, request.UserID, proposed, ed25519.PublicKey(proposed.QUICPublicKey[:]), request.Now)
		return err
	})
	return result, err
}

func (r *SQLRepository) registerTx(ctx context.Context, tx *db.Tx, operationID, userID string, proposed wire.Certificate, signer ed25519.PublicKey, now time.Time) (wire.Certificate, error) {
	if len(signer) != ed25519.PublicKeySize || proposed.KeyID != keyIDForFingerprint(sha256.Sum256(signer)) {
		return wire.Certificate{}, wire.ErrIdentity
	}
	q := tx.Queries()
	requestHash := sha256.Sum256(proposed.Raw)
	var result wire.Certificate
	existingOperation, err := q.GetPeerEndpointCertificateOperationForUpdate(ctx, operationID)
	if err == nil {
		if existingOperation.UserID != userID || !bytes.Equal(existingOperation.RequestHash, requestHash[:]) || !bytes.Equal(existingOperation.CertificateFingerprint, proposed.Fingerprint[:]) {
			return wire.Certificate{}, ErrConflict
		}
		row, getErr := q.GetPeerEndpointCertificateByFingerprint(ctx, existingOperation.CertificateFingerprint)
		if getErr != nil {
			return wire.Certificate{}, getErr
		}
		return certificateFromRow(row, now)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return wire.Certificate{}, err
	}
	// The signed not-before time is backdated for clock skew: every stored time is the server's request clock.
	if _, err := q.RevokeSupersededPeerEndpointCertificates(ctx, dbsqlc.RevokeSupersededPeerEndpointCertificatesParams{Now: sql.NullTime{Time: now, Valid: true}, UserID: userID, EndpointID: proposed.EndpointID, Generation: int64(proposed.Generation), Serial: int64(proposed.Serial)}); err != nil {
		return wire.Certificate{}, err
	}
	row, err := q.CreatePeerEndpointCertificate(ctx, dbsqlc.CreatePeerEndpointCertificateParams{
		Fingerprint: proposed.Fingerprint[:], UserID: userID, KeyID: proposed.KeyID, EndpointID: proposed.EndpointID,
		Role: proposed.Role.String(), Generation: int64(proposed.Generation), Serial: int64(proposed.Serial),
		Certificate: proposed.Raw, QuicPublicKey: proposed.QUICPublicKey[:],
		SignerPublicKey: signer,
		IssuedAt:        proposed.IssuedAt, ExpiresAt: proposed.ExpiresAt,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return wire.Certificate{}, ErrConflict
	}
	if err != nil {
		return wire.Certificate{}, err
	}
	if _, err := q.CreatePeerEndpointCertificateOperation(ctx, dbsqlc.CreatePeerEndpointCertificateOperationParams{OperationID: operationID, UserID: userID, RequestHash: requestHash[:], CertificateFingerprint: proposed.Fingerprint[:], CreatedAt: now}); err != nil {
		return wire.Certificate{}, err
	}
	result, err = certificateFromRow(row, now)
	if err != nil {
		return wire.Certificate{}, err
	}
	if err := r.audit.WriteTx(ctx, tx, audit.Event{
		ActorUserID: userID, ActorType: audit.ActorUser, EventType: "peer_endpoint.certificate_registered",
		ResourceType: "peer_endpoint_certificate", ResourceID: hex.EncodeToString(proposed.Fingerprint[:]),
		IdempotencyKey: operationID, Metadata: map[string]any{"endpoint_id": proposed.EndpointID, "role": proposed.Role.String(), "generation": proposed.Generation, "serial": proposed.Serial},
	}); err != nil {
		return wire.Certificate{}, err
	}
	return result, nil
}

func (r *SQLRepository) Get(ctx context.Context, userID, endpointID string, generation uint64, now time.Time) (wire.Certificate, error) {
	if r == nil || ctx == nil || !wire.ValidIdentifier(userID) || !wire.ValidIdentifier(endpointID) || generation == 0 || generation > wire.MaximumInteger || now.IsZero() {
		return wire.Certificate{}, wire.ErrInvalid
	}
	var result wire.Certificate
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		row, err := tx.Queries().GetActivePeerEndpointCertificateForUpdate(ctx, dbsqlc.GetActivePeerEndpointCertificateForUpdateParams{UserID: userID, EndpointID: endpointID, Generation: int64(generation), Now: now.UTC()})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		result, err = certificateFromRow(row, now)
		return err
	})
	return result, err
}

func certificateFromRow(row dbsqlc.PeerEndpointCertificate, now time.Time) (wire.Certificate, error) {
	if len(row.SignerPublicKey) != ed25519.PublicKeySize {
		return wire.Certificate{}, ErrUnavailable
	}
	keyFingerprint := sha256.Sum256(row.SignerPublicKey)
	if row.KeyID != keyIDForFingerprint(keyFingerprint) {
		return wire.Certificate{}, ErrConflict
	}
	certificate, err := wire.Verify(row.Certificate, row.SignerPublicKey, wire.Expected{AccountID: row.UserID, EndpointID: row.EndpointID, Role: roleFromString(row.Role), Generation: uint64(row.Generation), Serial: uint64(row.Serial)}, now)
	if err != nil {
		return wire.Certificate{}, err
	}
	if !bytes.Equal(row.Fingerprint, certificate.Fingerprint[:]) || !bytes.Equal(row.QuicPublicKey, certificate.QUICPublicKey[:]) || !row.IssuedAt.Equal(certificate.IssuedAt) || !row.ExpiresAt.Equal(certificate.ExpiresAt) {
		return wire.Certificate{}, ErrConflict
	}
	certificate.KeyID = row.KeyID
	certificate.RootFingerprint = keyFingerprint
	return certificate, nil
}

func roleFromString(value string) wire.Role {
	switch value {
	case "cli":
		return wire.RoleCLI
	case "machine":
		return wire.RoleMachine
	default:
		return 0
	}
}
