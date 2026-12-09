package controlplane

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
)

var (
	ErrConfigCredentialInvalid = errors.New("config credential request is invalid")
	ErrConfigCredentialReplay  = errors.New("config credential request conflicts with an existing operation")
	// ErrConfigNotAssigned: the machine proved who it is, but it has no eligible configuration assignment (none, not
	// consented, or consented to an older warning). It is an answer, not a rejected credential: the worker waits for the
	// machine's config topic instead of retrying. A removed machine or a bad proof stays ErrConfigCredentialInvalid.
	ErrConfigNotAssigned = errors.New("machine has no eligible configuration assignment")
)

type ConfigCredentialService struct {
	store           *db.DB
	signer          *mint.Provider
	issuer          string
	encryptionKey   string
	clock           func() time.Time
	warningRevision string
	mode            string
}

func NewConfigCredentialService(store *db.DB, signer *mint.Provider, issuer, encryptionKey string) *ConfigCredentialService {
	return &ConfigCredentialService{store: store, signer: signer, issuer: strings.TrimRight(issuer, "/"), encryptionKey: encryptionKey, clock: func() time.Time { return time.Now().UTC() }}
}

func (s *ConfigCredentialService) SetWarningRevision(revision string) {
	s.warningRevision = strings.TrimSpace(revision)
}
func (s *ConfigCredentialService) SetMode(mode string) {
	s.mode = strings.TrimSpace(mode)
}

type ConfigCredential struct {
	Credential        string    `json:"credential"`
	EnvironmentID     string    `json:"environment_id"`
	MachineID         string    `json:"machine_id"`
	MachineAlias      string    `json:"machine_alias"`
	AssignmentID      string    `json:"assignment_id"`
	AssignmentVersion int64     `json:"assignment_version"`
	WarningRevision   string    `json:"warning_revision"`
	ExpiresAt         time.Time `json:"expires_at"`
}

func (s *ConfigCredentialService) Issue(ctx context.Context, identityToken string, proof, body []byte, method, path string) (ConfigCredential, error) {
	if s == nil || s.signer == nil || s.store == nil || s.issuer == "" || s.encryptionKey == "" {
		return ConfigCredential{}, ErrConfigCredentialInvalid
	}
	claims, err := (&EnrollmentService{store: s.store, signer: s.signer, issuer: s.issuer, clock: s.clock}).VerifyMachineRequest(ctx, identityToken, proof, method, path, body)
	if err != nil {
		return ConfigCredential{}, err
	}
	if s.mode != "read_only" && s.mode != "leased_writes" {
		return ConfigCredential{}, ErrConfigCredentialInvalid
	}
	requestHash := sha256.Sum256(append([]byte(claims.MachineID+"\x00"+claims.EnvironmentID+"\x00"), body...))
	operationKey := "config-credential:" + claims.MachineID + ":" + claims.OperationID
	now := s.clock().UTC()
	var result ConfigCredential
	issuedNew := false
	err = s.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		existing, getErr := tx.Queries().GetControlConfigCredentialByOperation(ctx, operationKey)
		if getErr == nil && (!bytes.Equal(existing.RequestHash, requestHash[:]) || existing.RevokedAt.Valid || !existing.ExpiresAt.After(now)) {
			return ErrConfigCredentialReplay
		}
		// The machine's current name: a rename changes it, which restarts the daemon's config sync (supervisor binding check).
		// Read first: a machine removed since its proof was verified is a rejected credential, not "not assigned".
		machine, err := tx.Queries().GetActiveUserMachineForControl(ctx, claims.MachineID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrConfigCredentialInvalid
			}
			return err
		}
		assignment, err := tx.Queries().GetEligibleMachineConfigAssignment(ctx, dbsqlc.GetEligibleMachineConfigAssignmentParams{MachineID: claims.MachineID, EnvironmentID: claims.EnvironmentID, InstallationGeneration: claims.InstallationGeneration})
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrConfigNotAssigned
			}
			return err
		}
		if s.warningRevision == "" {
			return ErrConfigCredentialInvalid
		}
		// Consent to an older warning: the owner accepts the current one (a version bump that moves the config topic).
		if !assignment.WarningRevision.Valid || assignment.WarningRevision.String != s.warningRevision {
			return ErrConfigNotAssigned
		}
		if getErr == nil {
			if !bytes.Equal(existing.RequestHash, requestHash[:]) || existing.AssignmentID != assignment.ID || existing.WarningRevision.String != s.warningRevision || existing.RevokedAt.Valid || !existing.ExpiresAt.After(now) {
				return ErrConfigCredentialReplay
			}
			plaintext, decryptErr := secrets.Decrypt(s.encryptionKey, existing.CredentialCiphertext)
			if decryptErr != nil || json.Unmarshal([]byte(plaintext), &result) != nil {
				return ErrConfigCredentialInvalid
			}
			result.MachineAlias = machine.Alias
			return nil
		}
		if !errors.Is(getErr, sql.ErrNoRows) {
			return getErr
		}
		jti, err := randomHex("token")
		if err != nil {
			return err
		}
		machineID := claims.MachineID
		if strings.TrimSpace(machineID) == "" || assignment.MachineID != machineID {
			return ErrConfigCredentialInvalid
		}
		expiresAt := admission.Expiry(s.signer, now)
		token, err := admission.Sign(s.signer, mint.CredentialInput{Issuer: s.issuer, Audience: "paperboat-machine", Subject: claims.MachineID, JTI: jti, IssuedAt: now, ExpiresAt: expiresAt, CredentialClass: "config_sync", Scopes: []string{"config:pull", "config:apply", "config:report"}, EnvironmentID: claims.EnvironmentID, MachineID: machineID, InstallationGeneration: claims.InstallationGeneration, AssignmentID: assignment.ID, WarningRevision: assignment.WarningRevision.String})
		if err != nil {
			return err
		}
		result = ConfigCredential{Credential: token, EnvironmentID: claims.EnvironmentID, MachineID: claims.MachineID, MachineAlias: machine.Alias, AssignmentID: assignment.ID, AssignmentVersion: assignment.Version, WarningRevision: assignment.WarningRevision.String, ExpiresAt: expiresAt}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		ciphertext, err := secrets.Encrypt(s.encryptionKey, string(encoded))
		if err != nil {
			return err
		}
		if _, err = tx.Queries().CreateControlConfigCredential(ctx, dbsqlc.CreateControlConfigCredentialParams{Jti: jti, OperationKey: operationKey, RequestHash: requestHash[:], EnvironmentID: claims.EnvironmentID, MachineID: claims.MachineID, AssignmentID: assignment.ID, WarningRevision: assignment.WarningRevision, CredentialCiphertext: ciphertext, ExpiresAt: expiresAt}); err != nil {
			return err
		}
		issuedNew = true
		// Issued automatically on every sync (a 2-minute credential): operational, not an audit event (it was the most
		// frequent row of audit_events). serverdiagnostics counts issuances.
		return nil
	})
	if err == nil && issuedNew {
		serverdiagnostics.ControlCredentialIssued()
	}
	return result, err
}
