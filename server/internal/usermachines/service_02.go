package usermachines

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/emailpolicy"
	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/secrets"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/base64url"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

func (s *Service) validateAuthenticatedMachineInstallationMachine(machine UserMachine, in AuthenticatedMachineInstallationInput) (UserMachine, error) {
	if machine.SeatState != "occupied" ||
		machine.InstallationGeneration != in.InstallationGeneration || machine.PublicIdentityKey != in.PublicIdentityKey {
		return UserMachine{}, ErrInvalidMachineInstallation
	}
	pairingInput := PairingInput{
		Verifier: in.Verifier, Alias: machine.Alias, Platform: machine.Platform,
		Architecture: machine.Architecture, WorkspaceRoot: machine.WorkspaceRoot,
		PublicIdentityKey: machine.PublicIdentityKey, RuntimeVersions: machine.InstalledRuntimeVersions,
		SSHUser: in.SSHUser, SSHPort: in.SSHPort, CanReuseRuntimeIdentity: in.CanReuseRuntimeIdentity,
	}
	if err := s.validatePairing(pairingInput); err != nil {
		return UserMachine{}, ErrInvalidMachineInstallation
	}
	return machine, nil
}

func authenticatedMachineInstallationPairingMatches(pairing dbsqlc.UserMachinePairing, userID, cliClientSessionID string, machine UserMachine, in AuthenticatedMachineInstallationInput, verifierHash []byte, now time.Time) bool {
	return authenticatedMachineInstallationPairingFieldsMatch(pairing, userID, machine, in, verifierHash) &&
		pairing.AuthenticatedSetupCLISessionID.Valid && pairing.AuthenticatedSetupCLISessionID.String == cliClientSessionID &&
		slices.Contains([]string{"approved", "consumed"}, pairing.State) && now.Before(pairing.ExpiresAt)
}

func authenticatedMachineInstallationPairingFieldsMatch(pairing dbsqlc.UserMachinePairing, userID string, machine UserMachine, in AuthenticatedMachineInstallationInput, verifierHash []byte) bool {
	return pairing.AuthenticatedSetupCLISessionID.Valid &&
		pairing.AuthenticatedSetupOperationID.Valid && pairing.AuthenticatedSetupOperationID.String == in.OperationID &&
		pairing.AuthenticatedSetupGeneration.Valid && pairing.AuthenticatedSetupGeneration.Int64 == in.InstallationGeneration &&

		pairing.ApprovedByUserID.Valid && pairing.ApprovedByUserID.String == userID && pairing.UserMachineID.Valid && pairing.UserMachineID.String == machine.ID &&
		pairing.PublicIdentityKey.String == machine.PublicIdentityKey && bytes.Equal(pairing.VerifierHash, verifierHash) &&
		pairing.RequestedAlias.String == machine.Alias && pairing.Platform.String == machine.Platform && pairing.Architecture.String == machine.Architecture &&
		pairing.WorkspaceRoot.String == machine.WorkspaceRoot && bytes.Equal(pairing.RuntimeVersions, machine.InstalledRuntimeVersions) && pairing.CanReuseRuntimeIdentity == in.CanReuseRuntimeIdentity && pairing.KeepAwake == in.KeepAwake &&
		pairing.SshUser == (sql.NullString{String: in.SSHUser, Valid: in.SSHUser != ""}) && pairing.SshPort == (sql.NullInt32{Int32: int32(in.SSHPort), Valid: in.SSHPort != 0}) &&
		pairing.PublicIdentityKey.String == machine.PublicIdentityKey && bytes.Equal(pairing.VerifierHash, verifierHash)
}

func (s *Service) authenticatedMachineInstallationMaterialForRetry(pairing dbsqlc.UserMachinePairing, machine UserMachine, in AuthenticatedMachineInstallationInput) (string, error) {
	plaintext, err := secrets.Decrypt(s.encryptionKey, pairing.InstallationConfigCiphertext)
	if err != nil {
		return "", ErrMachineInstallationOperationConflict
	}
	binding, err := authenticatedMachineInstallationMaterialBindingFromPlaintext([]byte(plaintext))
	if err != nil || binding.MachineID != machine.ID || binding.EnvironmentID != machine.EnvironmentID ||
		binding.Generation != in.InstallationGeneration ||
		binding.ReuseIdentity != in.CanReuseRuntimeIdentity ||
		!s.authenticatedMachineInstallationMaterialMatches(pairing.InstallationConfigCiphertext, machine.ID, machine.EnvironmentID, in.InstallationGeneration, pairing.AuthenticatedSetupHelperEnrollmentID) {
		return "", ErrMachineInstallationOperationConflict
	}
	return authenticatedMachineInstallationMaterialSessionID([]byte(plaintext))
}

func authenticatedMachineInstallationMaterialSessionID(plaintext []byte) (string, error) {
	sessionJSON, err := clientSessionFromInstallationMaterial([]byte(plaintext))
	if err != nil || len(sessionJSON) == 0 {
		return "", ErrInvalidMachineInstallation
	}
	var session installationClientSession
	if err := json.Unmarshal(sessionJSON, &session); err != nil || session.Schema != "paperboat.cli-session/v1" ||
		strings.TrimSpace(session.SessionID) == "" || strings.TrimSpace(session.AccessToken) == "" || strings.TrimSpace(session.RefreshToken) == "" {
		return "", ErrInvalidMachineInstallation
	}
	return session.SessionID, nil
}

func (s *Service) authorizeAuthenticatedMachineInstallationRetry(ctx context.Context, tx *db.Tx, userID, cliClientSessionID string, machine UserMachine, pairing dbsqlc.UserMachinePairing, materialSessionID string) error {
	if pairing.AuthenticatedSetupCLISessionID.Valid && pairing.AuthenticatedSetupCLISessionID.String == cliClientSessionID {
		return nil
	}
	// Once bootstrap has switched the local profile, the original setup session
	// may be revoked and the pairing intentionally expired. Recovery is allowed
	// only through the exact active CLI session embedded in the encrypted
	// material, and that session must already be bound to this machine.
	if materialSessionID == "" || materialSessionID != cliClientSessionID || s.cliClientID == "" {
		return ErrInvalidMachineInstallation
	}
	session, err := tx.Queries().GetActiveClientSessionForUserMachine(ctx, dbsqlc.GetActiveClientSessionForUserMachineParams{
		ID: cliClientSessionID, UserID: userID, UserMachineID: sql.NullString{String: machine.ID, Valid: true},
	})
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidMachineInstallation
	}
	if err != nil {
		return err
	}
	if session.ClientID != s.cliClientID {
		return ErrInvalidMachineInstallation
	}
	return nil
}

type SetupInput struct {
	Alias, Platform, Architecture, WorkspaceRoot, PublicIdentityKey string
	// DeviceType is the daemon's detected device type; unknown or empty is stored as unset.
	DeviceType         string
	RuntimeVersions    json.RawMessage
	AcceptBetaPlatform bool
	KeepAwake          bool
	// AliasExplicit: see PairingInput.AliasExplicit.
	AliasExplicit bool
	// CLIClientSessionID is the session doing the setup; a recipe session is bound to the machine.
	CLIClientSessionID string
	// SignedInWithToken: an API token signed the machine in, not a person.
	SignedInWithToken bool
}

func optInUserMachineKeepAwake(ctx context.Context, tx *db.Tx, userID string, row dbsqlc.UserMachine, keepAwake bool) (dbsqlc.UserMachine, error) {
	if !keepAwake || row.AvailabilityMode == "keep_awake" {
		return row, nil
	}
	return tx.Queries().OptInUserMachineKeepAwake(ctx, dbsqlc.OptInUserMachineKeepAwakeParams{ID: row.ID, UserID: userID})
}

func (s *Service) Setup(ctx context.Context, userID string, in SetupInput) (UserMachine, error) {
	userID = strings.TrimSpace(userID)
	in.Alias = sanitizeMachineAlias(in.Alias)
	workspaceRoot, validWorkspace := canonicalWorkspaceRoot(in.Platform, in.WorkspaceRoot)
	publicKey, keyErr := base64url.Decode(strings.TrimSpace(in.PublicIdentityKey))
	if userID == "" || invalidMachineAlias(in.Alias) || !validMachineArchitecture(in.Architecture) ||
		!supportedMachineTarget(strings.ToLower(strings.TrimSpace(in.Platform)), strings.ToLower(strings.TrimSpace(in.Architecture))) ||
		!validWorkspace ||
		!slices.Contains(s.policy.AllowedPlatforms, strings.ToLower(strings.TrimSpace(in.Platform))) ||
		keyErr != nil || len(publicKey) != ed25519.PublicKeySize {
		return UserMachine{}, ErrInvalidSetup
	}
	if s.issuer == "" || s.helperListenPort == 0 {
		return UserMachine{}, ErrProvisioningUnavailable
	}
	in.WorkspaceRoot = workspaceRoot
	if len(in.RuntimeVersions) == 0 {
		in.RuntimeVersions = json.RawMessage(`{}`)
	}
	var result UserMachine
	var refusedID string // the team machine this account may not manage now
	// Setup may occupy a seat: it queues on the account's machine lock before its snapshot, as approve does.
	err := planlimits.InTxHolding(ctx, s.db, planlimits.Scope{Account: userID}, planlimits.Machines, func(ctx context.Context, tx *db.Tx) error {
		in := in // written below, and this runs again after a serialization failure
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		key := sql.NullString{String: strings.TrimSpace(in.PublicIdentityKey), Valid: true}
		row, err := tx.Queries().GetUserMachineByPublicIdentityForUpdate(ctx, key)
		if err == nil {
			if refusedID, err = mayInstallTx(ctx, tx, userID, row); err != nil {
				return err
			}
			// Before the platform check: a recipe session learns nothing about a machine that is not its own.
			if err := refuseRecipeAdoptionTx(ctx, tx, row.ID); err != nil {
				return err
			}
			if err := refuseOutsideTokenTeamTx(ctx, tx, teamTokenTeam(ctx), row.ID); err != nil {
				return err
			}
			if row.Platform != strings.ToLower(strings.TrimSpace(in.Platform)) || row.Architecture != strings.ToLower(strings.TrimSpace(in.Architecture)) || row.WorkspaceRoot != in.WorkspaceRoot {
				return ErrInvalidSetup
			}
			if !in.AliasExplicit {
				// A hostname-derived name never renames a machine that is already set up: it may hold a numbered
				// name (homelab-1) because another machine has the plain one.
				in.Alias = row.Alias
			}
			if row, err = applyDetectedDeviceType(ctx, tx, row, detectedDeviceType(in.DeviceType)); err != nil {
				return err
			}
			previousAlias := row.Alias
			row, err = tx.Queries().UpdateUserMachineMetadata(ctx, dbsqlc.UpdateUserMachineMetadataParams{ID: row.ID, UserID: userID, Alias: strings.TrimSpace(in.Alias), RuntimeVersions: in.RuntimeVersions})
			if err != nil {
				return err
			}
			if err := s.auditRename(ctx, tx, userID, previousAlias, row); err != nil {
				return err
			}

			row, err = s.completeAuthenticatedMachineInstallationTx(ctx, tx, userID, row, in)
			if err != nil {
				return err
			}

			row, err = optInUserMachineKeepAwake(ctx, tx, userID, row, in.KeepAwake)
			if err != nil {
				return err
			}

			if err := s.ensureHelperRoute(ctx, tx, row.ID, row.EnvironmentID); err != nil {
				return err
			}

			if err := attachRecipeMachineTx(ctx, tx, userID, row.ID, in.CLIClientSessionID); err != nil {
				return err
			}
			result = mapMachine(row)
			return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "machine.setup_resumed", ResourceType: "machine", ResourceID: row.ID, IdempotencyKey: "machine.setup_resumed:" + row.ID + ":" + strconv.FormatInt(row.Version, 10)})
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := refuseRecipeNewMachineTx(ctx); err != nil {
			return err
		}
		if err := emailpolicy.ConfirmedTx(ctx, tx, userID); err != nil {
			return err
		}
		machineID := newID("machine")
		team := teamTokenTeam(ctx)
		alias, err := allocateMachineAlias(ctx, tx.Queries(), userID, in.Alias, in.AliasExplicit && team == "")
		if err != nil {
			return err
		}
		asked := in.Alias
		in.Alias = alias // the installation step below writes in.Alias again
		row, err = tx.Queries().CreateEnrolledMachine(ctx, dbsqlc.CreateEnrolledMachineParams{
			ID: machineID, UserID: userID, EnvironmentID: machineID, Alias: alias,
			Platform: strings.ToLower(strings.TrimSpace(in.Platform)), Architecture: strings.ToLower(strings.TrimSpace(in.Architecture)),
			WorkspaceRoot: in.WorkspaceRoot, RuntimeVersions: in.RuntimeVersions, ConfiguredCapabilities: defaultConfiguredCapabilities(), PublicIdentityKey: key,
			DeviceTypeDetected: detectedDeviceType(in.DeviceType),
		})
		if taken := machinealias.Taken(err, ErrMachineNameConflict, alias); taken != nil {
			return taken
		}
		if err != nil {
			return err
		}
		if _, err := tx.Queries().CreateControlEnvironment(ctx, dbsqlc.CreateControlEnvironmentParams{ID: row.ID, WorkspaceID: row.ID, OwnerUserID: sql.NullString{String: userID, Valid: true}, DesiredState: "active"}); err != nil {
			return err
		}
		if team != "" {
			if row, err = giveToTokenTeamTx(ctx, tx, userID, team, row, asked, in.AliasExplicit); err != nil {
				return err
			}
			in.Alias = row.Alias
		}

		row, err = s.completeAuthenticatedMachineInstallationTx(ctx, tx, userID, row, in)
		if err != nil {
			return err
		}

		if err := s.ensureHelperRoute(ctx, tx, row.ID, row.EnvironmentID); err != nil {
			return err
		}

		row, err = optInUserMachineKeepAwake(ctx, tx, userID, row, in.KeepAwake)
		if err != nil {
			return err
		}
		if err := attachRecipeMachineTx(ctx, tx, userID, row.ID, in.CLIClientSessionID); err != nil {
			return err
		}
		if _, recipe := auth.RecipeFromContext(ctx); s.Notice != nil && !recipe && !in.SignedInWithToken {
			if err := s.Notice(ctx, tx, userID, "A new machine was added to your account", "Its name is "+row.Alias+". If you do not know it, remove it under Machines first."); err != nil {
				return err
			}
		}
		result = mapMachine(row)
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "machine.set_up", ResourceType: "machine", ResourceID: row.ID, IdempotencyKey: "machine.set_up:" + row.ID})
	})
	if taken := machinealias.Taken(err, ErrMachineNameConflict, in.Alias); taken != nil {
		return UserMachine{}, taken
	}

	if refusedID != "" {
		return UserMachine{}, s.nameSSORefusal(ctx, userID, refusedID, err)
	}
	if err == nil {
		result.Installation = &ClientInstallation{ControlURL: s.issuer, HelperListenAddress: fmt.Sprintf("127.0.0.1:%d", s.helperListenPort)}
	}
	return result, err
}

func (s *Service) completeAuthenticatedMachineInstallationTx(ctx context.Context, tx *db.Tx, userID string, row dbsqlc.UserMachine, in SetupInput) (dbsqlc.UserMachine, error) {
	var err error
	row, err = tx.Queries().UpdateUserMachineInstallation(ctx, dbsqlc.UpdateUserMachineInstallationParams{
		ID: row.ID, UserID: userID, Alias: strings.TrimSpace(in.Alias),
		WorkspaceRoot: in.WorkspaceRoot, RuntimeVersions: in.RuntimeVersions,
	})
	if err != nil {
		return dbsqlc.UserMachine{}, err
	}
	if row.SeatState == "released" {
		if err := s.reserveSeat(ctx, tx, userID, row.OwnerTeamID); err != nil {
			return dbsqlc.UserMachine{}, err
		}
		if n, err := tx.Queries().OccupyUserMachineSeat(ctx, dbsqlc.OccupyUserMachineSeatParams{ID: row.ID, UserID: userID}); err != nil || n != 1 {
			if err != nil {
				return dbsqlc.UserMachine{}, err
			}
			return dbsqlc.UserMachine{}, ErrEnrollmentState
		}
		if err := ensureMachineAddressLease(ctx, tx, row.ID); err != nil {
			return dbsqlc.UserMachine{}, err
		}
		row.SeatState = "occupied"
	} else if row.SeatState != "occupied" {
		return dbsqlc.UserMachine{}, ErrEnrollmentState
	}
	if err := s.ensureHelperRoute(ctx, tx, row.ID, row.EnvironmentID); err != nil {
		return dbsqlc.UserMachine{}, err
	}
	return row, nil
}

func (s *Service) CreatePairing(ctx context.Context, in PairingInput) (Pairing, error) {
	in.Alias = sanitizeMachineAlias(in.Alias)
	if err := s.validatePairing(in); err != nil {
		return Pairing{}, err
	}
	in.WorkspaceRoot, _ = canonicalWorkspaceRoot(in.Platform, in.WorkspaceRoot)
	verifierHash := sha256.Sum256([]byte(in.Verifier))
	code, err := randomCode(8)
	if err != nil {
		return Pairing{}, err
	}
	if len(in.RuntimeVersions) == 0 {
		in.RuntimeVersions = json.RawMessage(`{}`)
	}
	expires := s.now().UTC().Add(s.policy.PairingLifetime)
	params := dbsqlc.CreateUserMachinePairingParams{VerifierHash: verifierHash[:], UserCode: sql.NullString{String: code, Valid: true}, RequestedAlias: sql.NullString{String: strings.TrimSpace(in.Alias), Valid: true}, Platform: sql.NullString{String: strings.ToLower(strings.TrimSpace(in.Platform)), Valid: true}, Architecture: sql.NullString{String: strings.ToLower(strings.TrimSpace(in.Architecture)), Valid: true}, WorkspaceRoot: sql.NullString{String: in.WorkspaceRoot, Valid: true}, RuntimeVersions: in.RuntimeVersions, PublicIdentityKey: sql.NullString{String: strings.TrimSpace(in.PublicIdentityKey), Valid: true}, CanReuseRuntimeIdentity: in.CanReuseRuntimeIdentity, KeepAwake: in.KeepAwake, AliasExplicit: in.AliasExplicit, ExpiresAt: expires, ReplacesMachineID: sql.NullString{String: strings.TrimSpace(in.ReplacesMachineID), Valid: strings.TrimSpace(in.ReplacesMachineID) != ""}, DeviceTypeDetected: detectedDeviceType(in.DeviceType)}
	if in.SSHUser != "" || in.SSHPort != 0 {
		params.SshUser = sql.NullString{String: strings.TrimSpace(in.SSHUser), Valid: true}
		params.SshPort = sql.NullInt32{Int32: int32(in.SSHPort), Valid: true}
	}
	var row dbsqlc.UserMachinePairing
	var enrollmentUserID string
	var enrollmentID string
	if strings.TrimSpace(in.EnrollmentToken) == "" {
		params.ID = newID("pairing")
		row, err = s.db.Queries().CreateUserMachinePairing(ctx, params)
	} else {
		token := strings.TrimSpace(in.EnrollmentToken)

		tokenHash := enrollmentTokenHash(token)
		err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			enrollment, err := tx.Queries().GetBootstrapPairingForTokenUpdate(ctx, tokenHash[:])
			if errors.Is(err, sql.ErrNoRows) {
				return ErrEnrollmentTokenInvalid
			}
			if err != nil {
				return err
			}
			switch enrollment.InstallationState {
			case "cancelled", "revoked", "deleted":
				return ErrEnrollmentTokenInvalid
			}
			// The same client retrying after a lost response (same token, verifier and key) resumes its own
			// claim instead of a 409: only the holder of the verifier can do this (Tailscale's
			// control/controlclient/auth.go replays a registration with the same node key the same way).
			sameClient := bytes.Equal(enrollment.VerifierHash, verifierHash[:]) && enrollment.PublicIdentityKey == params.PublicIdentityKey
			// An approval that failed without a named refusal (a lost serialization race) released the claim before
			// any machine existed; the same client's retry reopens it for a fresh approval window.
			if sameClient && enrollment.InstallationState == "failed_retryable" && !enrollment.FailureCode.Valid && !enrollment.UserMachineID.Valid {
				if _, err := tx.Exec(ctx, `UPDATE user_machine_pairings SET state='pending',installation_state='awaiting_approval',expires_at=$2,updated_at=now() WHERE id=$1`, enrollment.ID, params.ExpiresAt); err != nil {
					return err
				}
				enrollment.State, enrollment.InstallationState, enrollment.ExpiresAt = "pending", "awaiting_approval", params.ExpiresAt
			}
			if sameClient && (enrollment.State == "approved" || enrollment.InstallationState == "awaiting_approval" && s.now().UTC().Before(enrollment.ExpiresAt)) {
				row, enrollmentUserID, enrollmentID = enrollment, enrollment.BootstrapOwnerAccount.String, enrollment.ID
				return nil
			}
			// A claimed verifier identifies a protected installation journal even
			// after expiry; never tell its owner this is a fresh expired grant.
			if len(enrollment.VerifierHash) != 0 {
				return ErrEnrollmentTokenUsed
			}
			if enrollment.InstallationState == "expired" || !s.now().UTC().Before(enrollment.ExpiresAt) {
				return ErrEnrollmentTokenExpired
			}
			if enrollment.InstallationState != "awaiting_bootstrap" {
				return ErrEnrollmentTokenUsed
			}
			enrollmentUserID = enrollment.BootstrapOwnerAccount.String
			enrollmentID = enrollment.ID
			if enrollment.ExpiresAt.Before(params.ExpiresAt) {
				params.ExpiresAt = enrollment.ExpiresAt
			}
			row, err = tx.Queries().ClaimBootstrapPairing(ctx, dbsqlc.ClaimBootstrapPairingParams{
				ID: enrollment.ID, VerifierHash: params.VerifierHash, UserCode: params.UserCode,
				RequestedAlias: params.RequestedAlias,
				Platform:       params.Platform, Architecture: params.Architecture, WorkspaceRoot: params.WorkspaceRoot,
				RuntimeVersions: params.RuntimeVersions, PublicIdentityKey: params.PublicIdentityKey,
				SshUser: params.SshUser, SshPort: params.SshPort,
				CanReuseRuntimeIdentity: params.CanReuseRuntimeIdentity, KeepAwake: params.KeepAwake, ReplacesMachineID: params.ReplacesMachineID, AliasExplicit: params.AliasExplicit, DeviceTypeDetected: params.DeviceTypeDetected,
			})
			if errors.Is(err, sql.ErrNoRows) {
				return ErrEnrollmentTokenExpired
			}
			if err != nil {
				return err
			}
			return nil
		})
	}
	if err != nil {
		return Pairing{}, err
	}
	// A dashboard-issued enrollment token is already authenticated by the
	// account owner. Consume the approval step immediately so a pasted command
	// is genuinely one-shot. The explicit pairing approval endpoint remains only
	// for requests whose device key is approved interactively by the account owner.
	if enrollmentUserID != "" {
		// A lost serialization race still releases the claim; the client gets a retryable 503 and its identical
		// retry reopens the claim above.
		ctx := withPairingToken(ctx, row.BootstrapOwnerAccount, row.ApiTokenID)
		if _, err := s.approve(ctx, auth.Origin{}, enrollmentUserID, row.UserCode.String); err != nil {
			// CreatePairing has already claimed the one-shot enrollment before
			// automatic approval. Approval runs in its own transaction because it
			// also serves the explicit dashboard approval endpoint; if it rolls
			// back, release the claim into the retryable state instead of leaving
			// the dashboard stuck at awaiting_approval.
			failedAt := s.now().UTC()
			cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cleanupCancel()
			if n, cleanupErr := s.db.Queries().FailBootstrapPairingApproval(cleanupCtx, dbsqlc.FailBootstrapPairingApprovalParams{
				PairingID: enrollmentID,
				UserID:    sql.NullString{String: enrollmentUserID, Valid: true},
				FailedAt:  failedAt,
				// The console names a refusal it can act on (remove machines or upgrade).
				FailureCode: enrollmentFailureCode(err),
			}); cleanupErr != nil || n != 1 {
				if cleanupErr == nil && errors.Is(err, ErrEnrollmentTokenExpired) {
					return Pairing{}, err // its token ended, and the command with it
				}
				if cleanupErr == nil {
					cleanupErr = fmt.Errorf("updated %d rows, want 1", n)
				}
				return Pairing{}, errors.Join(err, fmt.Errorf("release failed machine enrollment: %w", cleanupErr))
			}
			return Pairing{}, err
		}
	}
	return Pairing{ID: row.ID, UserCode: row.UserCode.String, ExpiresAt: row.ExpiresAt}, nil
}

func enrollmentFailureCode(err error) sql.NullString {
	var limit *planlimits.LimitError
	if errors.As(err, &limit) {
		return sql.NullString{String: limit.Code(), Valid: true}
	}
	return sql.NullString{}
}

type UserMachine struct {
	Ownership    string   `json:"ownership"`
	OwnerAccount string   `json:"owner_account,omitempty"`
	OwnerTeamID  string   `json:"owner_team_id,omitempty"`
	Permissions  []string `json:"permissions"`
	// Tags are the machine's tags in the selected workspace's policy file (tag:<name>).
	Tags []string `json:"tags"`
	// Recipe is the name of the recipe the machine was paired from; set only by the machine list.
	Recipe string `json:"recipe,omitempty"`
	// Update is the machine's latest update observation, null before its first report.
	Update    *UpdateObservation `json:"update"`
	CanManage bool               `json:"can_manage"`
	// CanMaintain: the viewer may look after the machine (policy action machine_manage); CanManage holds it too.
	CanMaintain   bool   `json:"can_maintain"`
	Shared        bool   `json:"shared"`
	ID            string `json:"id"`
	EnvironmentID string `json:"environment_id"`
	Alias         string `json:"alias"`
	Platform      string `json:"platform"`
	// DeviceType is the machine's effective device type (shared/devicetype): the user's override, else what the
	// daemon detected, else "". DeviceTypeOverride is null for Automatic.
	DeviceType         string  `json:"device_type"`
	DeviceTypeDetected string  `json:"device_type_detected"`
	DeviceTypeOverride *string `json:"device_type_override"`
	Architecture       string  `json:"architecture"`
	WorkspaceRoot      string  `json:"workspace_root"`
	State              string  `json:"state"`
	SeatState          string  `json:"seat_state"`
	Online             bool    `json:"online"`
	// RuntimeVersions is what the machine runs: {"pb": <version>} from its latest runtime observation,
	// or, before its first one, what its installation declared at pairing.
	RuntimeVersions json.RawMessage `json:"runtime_versions"`
	// InstalledRuntimeVersions is what the installation declared at pairing; installation matching
	// compares it with the pairing's own copy, so a heartbeat never changes that match.
	InstalledRuntimeVersions json.RawMessage     `json:"-"`
	Capabilities             MachineCapabilities `json:"capabilities"`
	PublicIdentityKey        string              `json:"public_identity_key"`
	AssignedIP               string              `json:"assigned_ip,omitempty"`
	NetworkApproved          bool                `json:"network_approved"`
	InstallationGeneration   int64               `json:"installation_generation"`
	EnrolledAt               *time.Time          `json:"enrolled_at,omitempty"`
	LastSeenAt               *time.Time          `json:"last_seen_at,omitempty"`
	Availability             AvailabilityPolicy  `json:"availability"`
	RuntimeDiagnostics       RuntimeDiagnostics  `json:"runtime_diagnostics"`
	Installation             *ClientInstallation `json:"installation,omitempty"`
	SSH                      *MachineSSH         `json:"ssh,omitempty"`
	// ExitNodeOffered: a machine manager offers the machine as an exit node (PUT /v1/machines/{id}/exit-node) in the selected
	// workspace; with none selected, in one of ExitWorkspaces.
	ExitNodeOffered bool `json:"exit_node_offered"`
	// ExitWorkspaces are the workspaces ("personal" or a team) it is offered in, as far as the viewer manages the machine or
	// may use it there. Only without a selected workspace.
	ExitWorkspaces []string `json:"exit_workspaces,omitempty"`
	// Reach is set when only a rule for ports, services or the exit node lets the viewer see the machine: what they may
	// use on it. The details they do not see are empty then (withoutDetails).
	Reach *MachineReach `json:"reach,omitempty"`
	// Phone is set on a machine running the Paperboat app, and only there.
	Phone *Phone `json:"app,omitempty"`
	// sortKey is the machine list's sort key of this row (Position).
	sortKey string
}

// MachineReach is what a viewer who does not see a machine's details may use on it.
type MachineReach struct {
	Ports    string   `json:"ports"` // "22,8000-8100"
	ExitNode bool     `json:"exit_node"`
	Services []string `json:"services"`
}

// withoutDetails keeps what naming and reaching the machine needs.
func (m UserMachine) withoutDetails(reach MachineReach) UserMachine {
	out := mapMachine(dbsqlc.UserMachine{})
	out.ID, out.EnvironmentID, out.Alias, out.State, out.SeatState, out.Online = m.ID, m.EnvironmentID, m.Alias, m.State, m.SeatState, m.Online
	out.Ownership, out.OwnerAccount, out.OwnerTeamID, out.Shared, out.Permissions = m.Ownership, m.OwnerAccount, m.OwnerTeamID, m.Shared, m.Permissions
	out.PublicIdentityKey, out.InstallationGeneration = m.PublicIdentityKey, m.InstallationGeneration
	out.NetworkApproved, out.AssignedIP, out.ExitNodeOffered = m.NetworkApproved, m.AssignedIP, reach.ExitNode
	out.ExitWorkspaces = m.ExitWorkspaces
	out.Tags, out.Reach, out.sortKey = []string{}, &reach, m.sortKey
	return out
}

type ClientInstallation struct {
	ControlURL          string `json:"control_url"`
	HelperListenAddress string `json:"helper_listen_address"`
}

type CapabilityAvailability struct {
	Configured bool `json:"configured"`
	Observed   bool `json:"observed"`
}

type MachineCapabilities struct {
	FileReceive          CapabilityAvailability `json:"file_receive"`
	TunnelHost           CapabilityAvailability `json:"tunnel_host"`
	TerminalHost         CapabilityAvailability `json:"terminal_host"`
	SessionHost          CapabilityAvailability `json:"session_host"`
	KeepAwake            CapabilityAvailability `json:"keep_awake"`
	EnvironmentInjection CapabilityAvailability `json:"environment_injection"`
}

func defaultConfiguredCapabilities() []string {
	return []string{"file_receive", "tunnel_host", "terminal_host", "session_host", "ssh_host", "keep_awake", "environment_injection"}
}

type RuntimeDiagnostics struct {
	WorkerGeneration    uint64     `json:"worker_generation"`
	OSBootID            string     `json:"os_boot_id,omitempty"`
	WorkerServiceScope  string     `json:"worker_service_scope"`
	ConnectorState      string     `json:"connector_state"`
	ConnectorGeneration uint64     `json:"connector_generation"`
	ObservedAt          *time.Time `json:"observed_at,omitempty"`
}

// Overview is the dashboard-safe accounting snapshot. Bytes are returned as
// integers so every client can choose its own display units without affecting
// the authoritative accounting values.
type Overview struct {
	MachineLimit      *int32 `json:"machine_limit"`
	AvailableMachines *int32 `json:"available_machines"`
	MachineCount      int32  `json:"machine_count"`
	BootstrapCommand  string `json:"bootstrap_command,omitempty"`
}

func (s *Service) Overview(ctx context.Context, userID string) (Overview, error) {
	out := Overview{BootstrapCommand: s.bootstrapCommand}
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		usage, err := planlimits.UsageTx(ctx, tx, planlimits.Scope{Account: userID})
		if err != nil {
			return err
		}
		machines := usage[planlimits.Machines]
		out.MachineCount = int32(machines.Used)
		if machines.Limit != nil {
			limit := int32(*machines.Limit)
			available := max(int32(0), limit-out.MachineCount)
			out.MachineLimit, out.AvailableMachines = &limit, &available
		}
		return nil
	})
	return out, err
}

type TerminalSession struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	Named        bool       `json:"named"` // a person chose Name
	Machine      string     `json:"machine"`
	IsDefault    bool       `json:"is_default"`
	State        string     `json:"state"`
	LastActiveAt *time.Time `json:"last_active_at,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// BandwidthReservation is a trusted capacity grant. A data-plane relay must
// forward no more than GrantedBytes before requesting another grant.
type BandwidthReservation struct {
	GrantedBytes int64 `json:"granted_bytes"`
	Exhausted    bool  `json:"exhausted"`
}

func transferDestinationWorkspace(ctx context.Context) string {
	if scope, ok := workspace.FromContext(ctx); ok {
		return scope.TeamID
	}
	return ""
}

func (s *Service) TransferDestinationDefault(ctx context.Context, userID string) (UserMachine, error) {
	row, err := s.db.Queries().GetUserTransferDestinationDefault(ctx, dbsqlc.GetUserTransferDestinationDefaultParams{UserID: userID, WorkspaceTeamID: transferDestinationWorkspace(ctx)})
	if errors.Is(err, sql.ErrNoRows) {
		return UserMachine{}, ErrNotFound
	}
	if err != nil {
		return UserMachine{}, err
	}
	if token := auth.ScopedToken(ctx); token.Valid {
		var sees bool
		if err := s.db.SQL().QueryRowContext(ctx, `SELECT paperboat.api_token_scope_sees($1,$2,NULL)`, token, row.ID).Scan(&sees); err != nil {
			return UserMachine{}, err
		} else if !sees {
			return UserMachine{}, ErrNotFound
		}
	}
	return mapMachine(row), nil
}

func (s *Service) SetTransferDestinationDefault(ctx context.Context, userID, machineID string) (UserMachine, error) {
	var result UserMachine
	wsTeam := transferDestinationWorkspace(ctx)
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if _, err := tx.Queries().SetUserTransferDestinationDefault(ctx, dbsqlc.SetUserTransferDestinationDefaultParams{UserID: userID, WorkspaceTeamID: wsTeam, MachineID: machineID}); errors.Is(err, sql.ErrNoRows) {
			return ErrTransferDestinationInvalid
		} else if err != nil {
			return err
		}
		row, err := tx.Queries().GetUserTransferDestinationDefault(ctx, dbsqlc.GetUserTransferDestinationDefaultParams{UserID: userID, WorkspaceTeamID: wsTeam})
		if err != nil {
			return err
		}
		result = mapMachine(row)
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "inbox.folder_changed", ResourceType: "user", ResourceID: userID, Metadata: map[string]any{"machine_id": machineID}})
	})
	return result, err
}

func (s *Service) ClearTransferDestinationDefault(ctx context.Context, userID string) error {
	wsTeam := transferDestinationWorkspace(ctx)
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		changed, err := tx.Queries().ClearUserTransferDestinationDefault(ctx, dbsqlc.ClearUserTransferDestinationDefaultParams{UserID: userID, WorkspaceTeamID: wsTeam})
		if err != nil || changed == 0 {
			return err
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "inbox.folder_reset", ResourceType: "user", ResourceID: userID})
	})
}

func (s *Service) TerminalSessionTransferDestination(ctx context.Context, userID, sessionID string) (UserMachine, error) {
	boundContext, _, err := s.transferSessionHost(ctx, userID, sessionID)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return UserMachine{}, ErrNotFound
	}
	if err != nil {
		return UserMachine{}, err
	}
	var result UserMachine
	err = s.db.InTx(boundContext, func(ctx context.Context, tx *db.Tx) error {
		machineID, err := lockTransferSession(ctx, tx, userID, sessionID)
		if err != nil {
			return ErrNotFound
		}
		var destinationID sql.NullString
		_, teamID := machineaccess.WorkspaceTeam(ctx)
		if err := tx.QueryRow(ctx, `SELECT transfer_destination_machine_id FROM user_machine_terminal_sessions
			WHERE id=$1 AND owner_account=$2 AND user_machine_id=$3
			AND owner_team_id IS NOT DISTINCT FROM $4::text AND deleted_at IS NULL`,
			sessionID, userID, machineID, teamID).Scan(&destinationID); errors.Is(err, sql.ErrNoRows) || !destinationID.Valid {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		row, err := s.machineForCapability(ctx, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{
			ID: destinationID.String, UserID: userID, Capability: "files",
		})
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, auth.ErrOutsideTokenScope) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.State == "revoked" || row.State == "disconnected" || row.State == "deleted" || row.SeatState != "occupied" {
			return ErrNotFound
		}
		result = mapMachine(row)
		return nil
	})
	return result, err
}

func (s *Service) SetTerminalSessionTransferDestination(ctx context.Context, userID, sessionID, machineID string) (UserMachine, error) {
	var result UserMachine
	boundContext, _, err := s.transferSessionHost(ctx, userID, sessionID)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return UserMachine{}, ErrTransferDestinationInvalid
	}
	if err != nil {
		return UserMachine{}, err
	}
	err = s.db.InTx(boundContext, func(ctx context.Context, tx *db.Tx) error {
		ownerMachineID, err := lockTransferSession(ctx, tx, userID, sessionID)
		if err != nil {
			return ErrTransferDestinationInvalid
		}
		row, err := s.machineForCapability(ctx, tx.Queries(), dbsqlc.GetUserMachineForCapabilityParams{
			ID: machineID, UserID: userID, Capability: "files",
		})
		if errors.Is(err, teams.ErrSSORequired) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) || row.State == "revoked" || row.State == "disconnected" || row.State == "deleted" || row.SeatState != "occupied" {
			return ErrTransferDestinationInvalid
		}
		if err != nil {
			return err
		}
		_, teamID := machineaccess.WorkspaceTeam(ctx)
		updated, err := tx.Exec(ctx, `UPDATE user_machine_terminal_sessions
			SET transfer_destination_machine_id=$1, version=version+1, updated_at=now()
			WHERE id=$2 AND owner_account=$3 AND user_machine_id=$4
			AND owner_team_id IS NOT DISTINCT FROM $5::text AND deleted_at IS NULL`,
			machineID, sessionID, userID, ownerMachineID, teamID)
		if err != nil {
			return err
		}
		if updated.RowsAffected() != 1 {
			return ErrTransferDestinationInvalid
		}
		result = mapMachine(row)
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "inbox.session_folder_changed", ResourceType: "terminal_session", ResourceID: sessionID, Metadata: map[string]any{"machine_id": machineID}})
	})
	return result, err
}

func (s *Service) ClearTerminalSessionTransferDestination(ctx context.Context, userID, sessionID string) error {
	boundContext, _, err := s.transferSessionHost(ctx, userID, sessionID)
	if errors.Is(err, ErrTerminalSessionNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.db.InTx(boundContext, func(ctx context.Context, tx *db.Tx) error {
		machineID, err := lockTransferSession(ctx, tx, userID, sessionID)
		if err != nil {
			return ErrNotFound
		}
		_, teamID := machineaccess.WorkspaceTeam(ctx)
		updated, err := tx.Exec(ctx, `UPDATE user_machine_terminal_sessions
			SET transfer_destination_machine_id=NULL, version=version+1, updated_at=now()
			WHERE id=$1 AND owner_account=$2 AND user_machine_id=$3
			AND owner_team_id IS NOT DISTINCT FROM $4::text AND deleted_at IS NULL`, sessionID, userID, machineID, teamID)
		if err != nil {
			return err
		}
		if updated.RowsAffected() != 1 {
			return ErrNotFound
		}
		return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "inbox.session_folder_reset", ResourceType: "terminal_session", ResourceID: sessionID})
	})
}

func (s *Service) OwnedEligibleMachines(ctx context.Context, userID string, machineIDs []string) ([]UserMachine, error) {
	result := make([]UserMachine, 0, len(machineIDs))
	for _, machineID := range machineIDs {
		row, err := s.db.Queries().GetUserMachineForUser(ctx, dbsqlc.GetUserMachineForUserParams{ID: machineID, UserID: userID})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if row.State != "revoked" && row.State != "disconnected" && row.State != "deleted" && row.SeatState == "occupied" {
			result = append(result, mapMachine(row))
		}
	}
	return result, nil
}

type ConnectionDescriptor = terminalprotocol.Descriptor

type ExecDescriptor = terminalprotocol.Operation

// ExecDescriptor issues an exec operation credential. The client runs the operation over its native peer connection,
// direct or relayed, so no edge route is needed (the descriptor names no address).
// Prior art: Tailscale SSH authorizes per connection from the netmap, independent of DERP reachability
// (ssh/tailssh/tailssh.go).
func (s *Service) ExecDescriptor(ctx context.Context, userID, sourceMachineID, userMachineID, cliClientSessionID, operationID string) (ExecDescriptor, error) {
	return s.operationDescriptor(ctx, execOperation, userID, sourceMachineID, userMachineID, cliClientSessionID, operationID)
}

// SSHDescriptor issues a managed SSH operation credential. Only a session the server authorizes per operation (an
// API token or recipe sign-in) needs one: hosts hold no standing rule for such a session, so every other session's
// SSH is admitted from the host's own signed rules with no request. Same checks and access session as an exec.
func (s *Service) SSHDescriptor(ctx context.Context, userID, sourceMachineID, userMachineID, cliClientSessionID, operationID string) (ExecDescriptor, error) {
	return s.operationDescriptor(ctx, sshOperation, userID, sourceMachineID, userMachineID, cliClientSessionID, operationID)
}

// operationKind is what one per-operation credential grants: the machine capability the caller must hold, the
// incoming capability the machine must offer, the credential class and scope the host checks (static_auth), and the
// access session's capability (its signed network scope, peerconsumer.NetworkCapability).
type operationKind struct{ capability, incoming, class, scope string }

var (
	execOperation = operationKind{capability: "exec", incoming: "terminal_host", class: "exec_operation", scope: "exec:operate"}
	sshOperation  = operationKind{capability: "managed_ssh", incoming: "ssh_host", class: "ssh_operation", scope: "ssh:operate"}
)

func (s *Service) operationDescriptor(ctx context.Context, kind operationKind, userID, sourceMachineID, userMachineID, cliClientSessionID, operationID string) (descriptor ExecDescriptor, returnErr error) {
	defer func() {
		auditErr := s.recordSDKAuthorization(ctx, userID, cliClientSessionID, userMachineID, operationID, kind.capability, returnErr)
		if auditErr != nil {
			if returnErr == nil {
				descriptor = ExecDescriptor{}
			}
			returnErr = errors.Join(returnErr, auditErr)
		}
	}()

	if !execOperationIDPattern.MatchString(operationID) {
		return ExecDescriptor{}, ErrExecOperationInvalid
	}
	if err := s.descriptorSourceAllowed(ctx, userID, sourceMachineID, cliClientSessionID, userMachineID, kind.capability); err != nil {
		return ExecDescriptor{}, err
	}
	row, err := s.machineForCapability(ctx, s.db.Queries(), dbsqlc.GetUserMachineForCapabilityParams{ID: userMachineID, UserID: userID, Capability: kind.capability})
	if errors.Is(err, sql.ErrNoRows) {
		return ExecDescriptor{}, ErrNotFound
	}
	if err != nil {
		return ExecDescriptor{}, err
	}
	incoming := kind.incoming
	if row.State != "online" || row.SeatState != "occupied" || !row.Online || !slices.Contains(row.ObservedCapabilities, incoming) || kind.capability != "exec" && !slices.Contains(row.ConfiguredCapabilities, incoming) {
		return ExecDescriptor{}, ErrMachineCapabilityUnavailable
	}
	if s.controlSigner == nil {
		return ExecDescriptor{}, errors.New("user-machine operation credential issuer is unavailable")
	}
	operation := operationAccess{claims: mint.CredentialInput{
		Issuer: s.issuer, Audience: "paperboat-machine", Subject: userID,
		CredentialClass: kind.class, Scopes: []string{kind.scope},
		EnvironmentID: row.EnvironmentID, MachineID: row.ID, SourceMachineID: sourceMachineID,
		UserID: userID, ActorAccountID: userID, CLIClientSessionID: cliClientSessionID, OperationID: operationID,
	}}
	if err := s.saveAccessSession(ctx, dbsqlc.CreateUserMachineAccessSessionParams{
		UserMachineID: row.ID, UserID: userID, EnvironmentID: row.EnvironmentID,
		CLIClientSessionID:  cliClientSessionID,
		HelperFileSessionID: "", Capabilities: []string{kind.capability}, OperationID: operationID,
	}, &operation); err != nil {
		return ExecDescriptor{}, err
	}
	return ExecDescriptor{
		OperationID: operationID,
		Environment: terminalprotocol.Environment{ID: row.EnvironmentID, Kind: terminalprotocol.EnvironmentMachine, ResourceID: row.ID, Alias: row.Alias, State: "ready", Root: row.WorkspaceRoot},
		Auth:        terminalprotocol.Auth{Method: "bearer", Token: operation.token, ExpiresAt: operation.claims.ExpiresAt, Scopes: []string{kind.scope}, AccessSessionID: operation.claims.AssignmentID},
		ExpiresAt:   operation.claims.ExpiresAt,
	}, nil
}

type FileTransferDescriptor = terminalprotocol.FileTransfer

// TransferIntent is the sender's mode and the declared total of its prepared batch (every file
// summed). Every send declares it; the credential signs the mode and, for Automatic, the total.
type TransferIntent struct {
	Direction     string
	Mode          string
	DeclaredBytes int64
}

// TransferTooLargeError refuses an Automatic transfer over the bound; Unlimited has none.
type TransferTooLargeError struct{ TotalBytes, MaxBytes int64 }

func (e *TransferTooLargeError) Error() string {
	return fmt.Sprintf("transfer of %d bytes is over the automatic bound of %d bytes", e.TotalBytes, e.MaxBytes)
}

func (s *Service) FileTransferDescriptor(ctx context.Context, userID, sourceMachineID, destinationMachineID, cliClientSessionID, sessionID string, intent TransferIntent) (FileTransferDescriptor, error) {
	return s.fileTransferDescriptor(ctx, userID, sourceMachineID, destinationMachineID, cliClientSessionID, sessionID, "", "", intent)
}

func (s *Service) FileTransferDescriptorForRequest(ctx context.Context, userID, sourceMachineID, destinationMachineID, cliClientSessionID, sessionID, requestID, manifestDigest string, intent TransferIntent) (FileTransferDescriptor, error) {
	return s.fileTransferDescriptor(ctx, userID, sourceMachineID, destinationMachineID, cliClientSessionID, sessionID, requestID, manifestDigest, intent)
}

// checkTransferIntent validates the mode and refuses Automatic over the policy bound.
func (s *Service) checkTransferIntent(intent TransferIntent) error {
	switch intent.Mode {
	case mint.TransferModeUnlimited:
		if intent.DeclaredBytes < 0 {
			return ErrInvalidTransferIntent
		}
		return nil
	case mint.TransferModeAutomatic:
		if intent.DeclaredBytes < 1 {
			return ErrInvalidTransferIntent
		}
		if bound := s.fileTransferPolicy.AutomaticMaxBatchBytes; intent.DeclaredBytes > bound {
			return &TransferTooLargeError{TotalBytes: intent.DeclaredBytes, MaxBytes: bound}
		}
		return nil
	default:
		return ErrInvalidTransferIntent
	}
}

// signedMaxBytes is the max_bytes claim: the declared total for Automatic, none for Unlimited.
func signedMaxBytes(intent TransferIntent) int64 {
	if intent.Mode == mint.TransferModeAutomatic {
		return intent.DeclaredBytes
	}
	return 0
}
