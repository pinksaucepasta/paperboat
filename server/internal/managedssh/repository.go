package managedssh

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// MachineReplacer removes the retired record of a computer that was added again, inside the
// transaction that moved its SSH host keys to the new record.
type MachineReplacer interface {
	ReplaceRetiredMachineTx(ctx context.Context, tx *db.Tx, userID, retiredID, replacementID string) error
}

// WithMachineReplacer installs the removal run when a new machine reports host keys that a
// retired record of the same account owned.
func (r *SQLRepository) WithMachineReplacer(replacer MachineReplacer) *SQLRepository {
	r.replacer = replacer
	return r
}

type SQLRepository struct {
	replacer MachineReplacer
	store    *db.DB
	audit    *audit.Writer
}

func NewSQLRepository(store *db.DB, writer *audit.Writer) (*SQLRepository, error) {
	if store == nil || writer == nil {
		return nil, wire.ErrInvalid
	}
	return &SQLRepository{store: store, audit: writer}, nil
}

func (r *SQLRepository) RegisterTarget(ctx context.Context, request RegisterTargetRequest) (MachineTarget, error) {
	var result MachineTarget
	requestHash := managedOperationHash(struct {
		MachineID  string
		Generation uint64
		OSUser     string
		Port       uint16
	}{request.UserMachineID, request.MachineGeneration, request.OSUser, request.TargetPort})
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		q := tx.Queries()
		if _, err := q.ResolveMachineSSHManagementAuthorityForUpdate(ctx, dbsqlc.ResolveMachineSSHManagementAuthorityForUpdateParams{MachineID: request.UserMachineID, UserID: request.ActorUserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
			return authorityError(err)
		}
		operation, err := managedOperationReplay(ctx, q, request.OperationID, request.ActorUserID, "target_register", requestHash)
		if err != nil {
			return err
		}
		row, err := q.GetMachineSSHTargetForUpdate(ctx, request.UserMachineID)
		if operation != nil {
			if err != nil {
				return err
			}
			if row.MachineGeneration != int64(request.MachineGeneration) || row.OsUser != request.OSUser || row.TargetPort != int32(request.TargetPort) {
				return ErrConflict
			}
			result, err = machineTargetFromRow(row)
			return err
		}
		eventType := "ssh.registered"
		if err == pgx.ErrNoRows {
			row, err = q.CreateMachineSSHTarget(ctx, dbsqlc.CreateMachineSSHTargetParams{UserMachineID: request.UserMachineID, MachineGeneration: int64(request.MachineGeneration), OsUser: request.OSUser, TargetPort: int32(request.TargetPort), Now: request.Now})
		} else if err == nil && row.MachineGeneration == int64(request.MachineGeneration) {
			if row.OsUser != request.OSUser || row.TargetPort != int32(request.TargetPort) {
				return ErrConflict
			}
			result, err = machineTargetFromRow(row)
			if err != nil {
				return err
			}
			return createManagedOperation(ctx, q, request.OperationID, request.ActorUserID, "target_register", requestHash, request.UserMachineID, result.ReconciliationVersion, request.Now)
		} else if err == nil && row.MachineGeneration < int64(request.MachineGeneration) {
			eventType = "ssh.registered_again"
			row, err = q.ReplaceMachineSSHTargetGeneration(ctx, dbsqlc.ReplaceMachineSSHTargetGenerationParams{MachineGeneration: int64(request.MachineGeneration), OsUser: request.OSUser, TargetPort: int32(request.TargetPort), Now: request.Now, UserMachineID: request.UserMachineID})
		} else if err == nil {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		result, err = machineTargetFromRow(row)
		if err != nil {
			return err
		}
		if err := createManagedOperation(ctx, q, request.OperationID, request.ActorUserID, "target_register", requestHash, request.UserMachineID, result.ReconciliationVersion, request.Now); err != nil {
			return err
		}
		return r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: request.ActorUserID, ActorType: audit.ActorUser, EventType: eventType, ResourceType: "machine_ssh_target", ResourceID: request.UserMachineID, IdempotencyKey: request.OperationID, Metadata: map[string]any{"machine_generation": result.MachineGeneration, "target_port": result.TargetPort, "reconciliation_version": result.ReconciliationVersion}})
	})
	return result, conflictOnUnique(err)
}

func (r *SQLRepository) UpdateTargetPort(ctx context.Context, request UpdateTargetPortRequest) (MachineTarget, error) {
	var result MachineTarget
	requestHash := managedOperationHash(struct {
		MachineID       string
		Generation      uint64
		Port            uint16
		ExpectedVersion uint64
	}{request.UserMachineID, request.MachineGeneration, request.TargetPort, request.ExpectedReconciliationVersion})
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		q := tx.Queries()
		if _, err := q.ResolveMachineSSHPortAuthorityForUpdate(ctx, dbsqlc.ResolveMachineSSHPortAuthorityForUpdateParams{MachineID: request.UserMachineID, UserID: request.ActorUserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
			return authorityError(err)
		}
		uses, err := usesSSH(ctx, q, request.ActorUserID, request.UserMachineID, request.MachineGeneration)
		if err != nil {
			return err
		}
		defer func() {
			if !uses {
				result.OSUser = ""
			}
		}()
		operation, err := managedOperationReplay(ctx, q, request.OperationID, request.ActorUserID, "target_update", requestHash)
		if err != nil {
			return err
		}
		current, err := q.GetMachineSSHTargetForUpdate(ctx, request.UserMachineID)
		if err == pgx.ErrNoRows {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		if operation != nil {
			if current.MachineGeneration != int64(request.MachineGeneration) || current.TargetPort != int32(request.TargetPort) || current.ReconciliationVersion <= int64(request.ExpectedReconciliationVersion) {
				return ErrConflict
			}
			result, err = machineTargetFromRow(current)
			return err
		}
		if current.MachineGeneration != int64(request.MachineGeneration) || current.ReconciliationVersion != int64(request.ExpectedReconciliationVersion) {
			return ErrConflict
		}
		if current.TargetPort == int32(request.TargetPort) {
			result, err = machineTargetFromRow(current)
			if err != nil {
				return err
			}
			return createManagedOperation(ctx, q, request.OperationID, request.ActorUserID, "target_update", requestHash, request.UserMachineID, result.ReconciliationVersion, request.Now)
		}
		row, err := q.UpdateMachineSSHTargetPort(ctx, dbsqlc.UpdateMachineSSHTargetPortParams{TargetPort: int32(request.TargetPort), Now: request.Now, UserMachineID: request.UserMachineID, MachineGeneration: int64(request.MachineGeneration), ExpectedReconciliationVersion: int64(request.ExpectedReconciliationVersion)})
		if err == pgx.ErrNoRows {
			return ErrConflict
		}
		if err != nil {
			return err
		}
		result, err = machineTargetFromRow(row)
		if err != nil {
			return err
		}
		if err := createManagedOperation(ctx, q, request.OperationID, request.ActorUserID, "target_update", requestHash, request.UserMachineID, result.ReconciliationVersion, request.Now); err != nil {
			return err
		}
		return r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: request.ActorUserID, ActorType: audit.ActorUser, EventType: "ssh.port_changed", ResourceType: "machine_ssh_target", ResourceID: request.UserMachineID, IdempotencyKey: request.OperationID, Metadata: map[string]any{"machine_generation": result.MachineGeneration, "target_port": result.TargetPort, "reconciliation_version": result.ReconciliationVersion}})
	})
	return result, err
}

func (r *SQLRepository) GetTarget(ctx context.Context, request GetTargetRequest) (MachineTarget, error) {
	var result MachineTarget
	// The target is read first: a missing or stale target answers ErrUnavailable exactly like a refused authority,
	// so nothing leaks, and the access functions run only when there is something to return.
	err := r.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		row, err := q.GetMachineSSHTarget(ctx, request.UserMachineID)
		if err == pgx.ErrNoRows {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		if row.MachineGeneration != int64(request.MachineGeneration) {
			return ErrUnavailable
		}
		uses, err := usesSSH(ctx, q, request.ActorUserID, request.UserMachineID, request.MachineGeneration)
		if err != nil {
			return err
		}
		if !uses {
			if _, err := q.ResolveMachineSSHPortAuthority(ctx, dbsqlc.ResolveMachineSSHPortAuthorityParams{MachineID: request.UserMachineID, UserID: request.ActorUserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
				return authorityError(err)
			}
		}
		result, err = machineTargetFromRow(row)
		if !uses {
			result.OSUser = ""
		}
		return err
	})
	return result, err
}

// usesSSH reports whether actor may use managed SSH on this installation of the machine. Who may only change the port
// gets the target without its OS user.
func usesSSH(ctx context.Context, q *dbsqlc.Queries, actor, machine string, generation uint64) (bool, error) {
	_, err := q.ResolveMachineSSHUseAuthority(ctx, dbsqlc.ResolveMachineSSHUseAuthorityParams{MachineID: machine, UserID: actor, MachineGeneration: int64(generation)})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (r *SQLRepository) ObserveHost(ctx context.Context, request ObserveHostRequest, proposed HostKeySet) (HostKeySet, error) {
	result, err := r.observeHost(ctx, request, proposed)
	if err == nil {
		// Machines may share host keys (a VM or container image cloned with its /etc/ssh keys): each is reached by its
		// own name over WireGuard and its node key authenticates it, so sharing is allowed. The machine list shows
		// the other live machine of the account with the same keys as a warning. Best effort: the answer stands.
		r.recordSharedHostKeys(ctx, request)
	}
	return result, err
}

// recordSharedHostKeys keeps machine_ssh_host_key_conflicts naming one other live machine of the account that owns
// one of this machine's host keys on another running computer (a co-hosted OS user with the same boot id is not a
// clone), or removes the row when there is none.
func (r *SQLRepository) recordSharedHostKeys(ctx context.Context, request ObserveHostRequest) {
	_, _ = r.store.SQL().ExecContext(ctx, `WITH other AS (
 SELECT o2.user_machine_id FROM paperboat.machine_ssh_host_key_owners o1
 JOIN paperboat.machine_ssh_host_key_owners o2 ON o2.account_id=o1.account_id AND o2.fingerprint=o1.fingerprint AND o2.user_machine_id<>o1.user_machine_id
 JOIN paperboat.user_machines b ON b.id=o2.user_machine_id AND b.deleted_at IS NULL AND b.state NOT IN ('revoked','deleted','disconnected')
 JOIN paperboat.user_machines a ON a.id=o1.user_machine_id
 WHERE o1.user_machine_id=$1 AND o1.account_id=$2 AND (a.os_boot_id IS NULL OR b.os_boot_id IS DISTINCT FROM a.os_boot_id)
 ORDER BY o2.first_observed_at, o2.user_machine_id LIMIT 1
), cleared AS (
 DELETE FROM paperboat.machine_ssh_host_key_conflicts WHERE user_machine_id=$1 AND NOT EXISTS(SELECT 1 FROM other)
)
INSERT INTO paperboat.machine_ssh_host_key_conflicts(user_machine_id,other_machine_id,observed_at) SELECT $1,user_machine_id,$3 FROM other
ON CONFLICT (user_machine_id) DO UPDATE SET other_machine_id=EXCLUDED.other_machine_id,observed_at=EXCLUDED.observed_at`, request.UserMachineID, request.UserID, request.Now.UTC())
}

func (r *SQLRepository) observeHost(ctx context.Context, request ObserveHostRequest, proposed HostKeySet) (HostKeySet, error) {
	var result HostKeySet
	requestHash := managedOperationHash(struct {
		MachineID             string
		MachineGeneration     uint64
		ObservationGeneration uint64
		Fingerprint           [32]byte
	}{request.UserMachineID, request.MachineGeneration, request.ObservationGeneration, proposed.Fingerprint})
	// Read committed behind the machine's authority lock (the sibling of UserCAs): the replay, observation, active and
	// pending set reads are FOR UPDATE rows of this machine, the account's clone checks run under its advisory lock
	// and key ownership is one INSERT .. ON CONFLICT DO NOTHING, so a report that queues behind a config write to its
	// machine beats a 40001 replay.
	err := r.store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		var supersededSetID, rejectedPendingSetID string
		if _, err := q.ResolveMachineSSHHostKeyAuthorityForUpdate(ctx, dbsqlc.ResolveMachineSSHHostKeyAuthorityForUpdateParams{UserMachineID: request.UserMachineID, UserID: request.UserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
			return authorityError(err)
		}
		operation, err := managedOperationReplay(ctx, q, request.OperationID, request.UserID, "host_keys_observe", requestHash)
		if err != nil {
			return err
		}
		if operation != nil {
			row, getErr := q.GetMachineSSHHostKeySetByID(ctx, operation.ResourceID)
			if getErr != nil {
				return getErr
			}
			if row.UserMachineID != request.UserMachineID || row.MachineGeneration != int64(request.MachineGeneration) || !bytes.Equal(row.SetFingerprint, proposed.Fingerprint[:]) {
				return ErrConflict
			}
			result, err = loadHostKeySet(ctx, q, row)
			return err
		}
		existing, err := q.GetMachineSSHHostKeySetByObservation(ctx, dbsqlc.GetMachineSSHHostKeySetByObservationParams{UserMachineID: request.UserMachineID, MachineGeneration: int64(request.MachineGeneration), ObservationGeneration: int64(request.ObservationGeneration)})
		if err == nil {
			if !bytes.Equal(existing.SetFingerprint, proposed.Fingerprint[:]) {
				return ErrConflict
			}
			result, err = loadHostKeySet(ctx, q, existing)
			if err != nil {
				return err
			}
			return createManagedOperation(ctx, q, request.OperationID, request.UserID, "host_keys_observe", requestHash, result.ID, result.ReconciliationVersion, request.Now)
		}
		if err != pgx.ErrNoRows {
			return err
		}
		active, activeErr := q.GetActiveMachineSSHHostKeySetForUpdate(ctx, request.UserMachineID)
		if activeErr == nil && active.MachineGeneration == int64(request.MachineGeneration) && bytes.Equal(active.SetFingerprint, proposed.Fingerprint[:]) {
			result, err = loadHostKeySet(ctx, q, active)
			if err != nil {
				return err
			}
			return createManagedOperation(ctx, q, request.OperationID, request.UserID, "host_keys_observe", requestHash, result.ID, result.ReconciliationVersion, request.Now)
		}
		if activeErr != nil && activeErr != pgx.ErrNoRows {
			return activeErr
		}
		if activeErr == nil && active.MachineGeneration != int64(request.MachineGeneration) {
			pending, pendingErr := q.GetPendingMachineSSHHostKeySetForUpdate(ctx, request.UserMachineID)
			if pendingErr == nil {
				rejected, err := q.RejectPendingMachineSSHHostKeySet(ctx, dbsqlc.RejectPendingMachineSSHHostKeySetParams{RejectedAt: sql.NullTime{Time: proposed.ObservedAt, Valid: true}, RejectionReason: sql.NullString{String: "machine_reenrolled", Valid: true}, ID: pending.ID})
				if err != nil {
					return err
				}
				rejectedPendingSetID = rejected.ID
			} else if pendingErr != pgx.ErrNoRows {
				return pendingErr
			}
			superseded, err := q.SupersedeActiveMachineSSHHostKeySet(ctx, active.ID)
			if err != nil {
				return err
			}
			supersededSetID = superseded.ID
			activeErr = pgx.ErrNoRows
		}
		state := "active"
		promotedAt := sql.NullTime{Time: proposed.ObservedAt, Valid: true}
		if activeErr == nil {
			state, promotedAt = "pending", sql.NullTime{}
			pending, pendingErr := q.GetPendingMachineSSHHostKeySetForUpdate(ctx, request.UserMachineID)
			if pendingErr == nil && !bytes.Equal(pending.SetFingerprint, proposed.Fingerprint[:]) {
				return ErrConflict
			}
			if pendingErr == nil {
				result, err = loadHostKeySet(ctx, q, pending)
				if err != nil {
					return err
				}
				return createManagedOperation(ctx, q, request.OperationID, request.UserID, "host_keys_observe", requestHash, result.ID, result.ReconciliationVersion, request.Now)
			}
			if pendingErr != pgx.ErrNoRows {
				return pendingErr
			}
		}
		// Owners of a key are no longer unique per account (co-hosted OS users): one observation per account at a time,
		// so two clones cannot both pass the checks below.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('managed-ssh-host-keys:' || $1, 0))`, request.UserID); err != nil {
			return err
		}
		var retiredOwners []string
		for _, key := range proposed.Keys {
			owner, ownerErr := q.GetMachineSSHHostKeyOwner(ctx, dbsqlc.GetMachineSSHHostKeyOwnerParams{AccountID: request.UserID, Fingerprint: key.Fingerprint[:], UserMachineID: request.UserMachineID})
			if ownerErr == nil && owner.UserMachineID != request.UserMachineID {
				// The same computer enrolled again (reset, reinstall): its host keys are
				// still recorded for the disconnected record, which no longer needs them.
				if released, err := releaseRetiredHostKeyOwner(ctx, q, request.UserID, key.Fingerprint[:]); err != nil {
					return err
				} else if released {
					// Keys are owned per machine: the owner found may be another live machine sharing them (a clone),
					// whose row stays. Only a retired owner is the same computer added again and is replaced.
					var ownerRetired bool
					if err := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM paperboat.machine_ssh_host_key_owners WHERE fingerprint=$1 AND user_machine_id=$2)`, key.Fingerprint[:], owner.UserMachineID).Scan(&ownerRetired); err != nil {
						return err
					}
					if ownerRetired {
						ownerErr = pgx.ErrNoRows
						if !slices.Contains(retiredOwners, owner.UserMachineID) {
							retiredOwners = append(retiredOwners, owner.UserMachineID)
						}
					}
				}
			}
			if ownerErr == nil && owner.UserMachineID != request.UserMachineID {
				// Another live machine of the account has the same key (a cloned image, or two OS users of one
				// computer): ownership is per machine, so this machine records its own row. recordSharedHostKeys
				// names the other machine as a warning.
				ownerErr = pgx.ErrNoRows
			}
			if ownerErr == nil {
				if owner.Algorithm != key.Algorithm || owner.PublicKey != key.PublicKey {
					return ErrConflict
				}
				continue
			}
			if ownerErr != pgx.ErrNoRows {
				return ownerErr
			}
			// DO NOTHING: ownership is unique per (fingerprint, machine) only; a row of this machine written
			// concurrently refuses cleanly instead of aborting the transaction on a unique violation.
			if _, err := q.CreateMachineSSHHostKeyOwner(ctx, dbsqlc.CreateMachineSSHHostKeyOwnerParams{Fingerprint: key.Fingerprint[:], UserMachineID: request.UserMachineID, AccountID: request.UserID, Algorithm: key.Algorithm, PublicKey: key.PublicKey, FirstObservedAt: proposed.ObservedAt}); errors.Is(err, pgx.ErrNoRows) {
				return ErrConflict
			} else if err != nil {
				return err
			}
		}
		// The new machine now owns host keys the retired record(s) of the same account
		// owned: it is the same computer added again, so the dead record is removed.
		if r.replacer != nil {
			for _, retiredID := range retiredOwners {
				if err := r.replacer.ReplaceRetiredMachineTx(ctx, tx, request.UserID, retiredID, request.UserMachineID); err != nil {
					return err
				}
			}
		}
		created, err := q.CreateMachineSSHHostKeySet(ctx, dbsqlc.CreateMachineSSHHostKeySetParams{ID: proposed.ID, UserMachineID: proposed.UserMachineID, MachineGeneration: int64(proposed.MachineGeneration), ObservationGeneration: int64(proposed.ObservationGeneration), SetFingerprint: proposed.Fingerprint[:], State: state, ReconciliationVersion: int64(proposed.ReconciliationVersion), ObservedAt: proposed.ObservedAt, PromotedAt: promotedAt})
		if err != nil {
			return err
		}
		for ordinal, key := range proposed.Keys {
			if err := q.AddMachineSSHHostKeyToSet(ctx, dbsqlc.AddMachineSSHHostKeyToSetParams{SetID: proposed.ID, UserMachineID: proposed.UserMachineID, Fingerprint: key.Fingerprint[:], Ordinal: int16(ordinal)}); err != nil {
				return err
			}
		}
		result, err = loadHostKeySet(ctx, q, created)
		if err != nil {
			return err
		}
		if err := createManagedOperation(ctx, q, request.OperationID, request.UserID, "host_keys_observe", requestHash, result.ID, result.ReconciliationVersion, request.Now); err != nil {
			return err
		}
		metadata := map[string]any{"user_machine_id": request.UserMachineID, "machine_generation": request.MachineGeneration, "observation_generation": request.ObservationGeneration, "set_fingerprint": hex.EncodeToString(result.Fingerprint[:]), "key_count": len(result.Keys), "state": result.State}
		if supersededSetID != "" {
			metadata["superseded_set_id"] = supersededSetID
		}
		if rejectedPendingSetID != "" {
			metadata["rejected_pending_set_id"] = rejectedPendingSetID
		}
		return r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: request.UserID, ActorType: audit.ActorUser, EventType: "ssh.host_keys_seen", ResourceType: "machine_ssh_host_key_set", ResourceID: result.ID, IdempotencyKey: request.OperationID, Metadata: metadata})
	})
	return result, conflictOnUnique(err)
}

func (r *SQLRepository) PromoteHost(ctx context.Context, request PromoteHostRequest) (HostKeySet, error) {
	var result HostKeySet
	requestHash := managedOperationHash(struct {
		MachineID   string
		Generation  uint64
		SetID       string
		Fingerprint [32]byte
	}{request.UserMachineID, request.MachineGeneration, request.SetID, request.ExpectedFingerprint})
	err := r.store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		q := tx.Queries()
		if _, err := q.ResolveMachineSSHManagementAuthorityForUpdate(ctx, dbsqlc.ResolveMachineSSHManagementAuthorityForUpdateParams{MachineID: request.UserMachineID, UserID: request.ActorUserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
			return authorityError(err)
		}
		operation, err := managedOperationReplay(ctx, q, request.OperationID, request.ActorUserID, "host_keys_promote", requestHash)
		if err != nil {
			return err
		}
		if operation != nil {
			active, getErr := q.GetMachineSSHHostKeySetByID(ctx, operation.ResourceID)
			if getErr != nil {
				return getErr
			}
			if active.State != "active" || active.ID != request.SetID || active.MachineGeneration != int64(request.MachineGeneration) || !bytes.Equal(active.SetFingerprint, request.ExpectedFingerprint[:]) {
				return ErrConflict
			}
			result, err = loadHostKeySet(ctx, q, active)
			return err
		}
		pending, err := q.GetPendingMachineSSHHostKeySetForUpdate(ctx, request.UserMachineID)
		if err == pgx.ErrNoRows {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		if pending.ID != request.SetID || pending.MachineGeneration != int64(request.MachineGeneration) || !bytes.Equal(pending.SetFingerprint, request.ExpectedFingerprint[:]) {
			return ErrConflict
		}
		active, err := q.GetActiveMachineSSHHostKeySetForUpdate(ctx, request.UserMachineID)
		if err == pgx.ErrNoRows {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		if _, err := q.SupersedeActiveMachineSSHHostKeySet(ctx, active.ID); err != nil {
			return err
		}
		promoted, err := q.PromotePendingMachineSSHHostKeySet(ctx, dbsqlc.PromotePendingMachineSSHHostKeySetParams{PromotedAt: sql.NullTime{Time: request.Now, Valid: true}, ID: pending.ID})
		if err != nil {
			return err
		}
		result, err = loadHostKeySet(ctx, q, promoted)
		if err != nil {
			return err
		}
		if err := createManagedOperation(ctx, q, request.OperationID, request.ActorUserID, "host_keys_promote", requestHash, result.ID, result.ReconciliationVersion, request.Now); err != nil {
			return err
		}
		// The host installs authorized keys for the new set on its next reconcile; wake it now (it listens to
		// machine_access), or pb ssh was refused for about a minute after pb ssh trust-host (Linux test machine 2026-10-27).
		if err := machineevents.Publish(ctx, tx, []string{request.UserMachineID}, machineevents.TopicMachineAccess); err != nil {
			return err
		}
		return r.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: request.ActorUserID, ActorType: audit.ActorUser, EventType: "ssh.host_keys_accepted", ResourceType: "machine_ssh_host_key_set", ResourceID: result.ID, IdempotencyKey: request.OperationID, Metadata: map[string]any{"user_machine_id": request.UserMachineID, "old_set_id": active.ID, "new_set_id": result.ID, "set_fingerprint": hex.EncodeToString(result.Fingerprint[:]), "machine_generation": request.MachineGeneration}})
	})
	return result, err
}

func (r *SQLRepository) GetActiveHost(ctx context.Context, request GetHostKeySetRequest) (HostKeySet, error) {
	return r.getHost(ctx, request, false)
}

func (r *SQLRepository) GetPendingHost(ctx context.Context, request GetHostKeySetRequest) (HostKeySet, error) {
	return r.getHost(ctx, request, true)
}

func (r *SQLRepository) getHost(ctx context.Context, request GetHostKeySetRequest, pending bool) (HostKeySet, error) {
	var result HostKeySet
	// As in GetTarget: a missing or stale set answers ErrUnavailable like a refused authority, before the access
	// functions run.
	err := r.store.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		q := tx.Queries()
		var row dbsqlc.MachineSshHostKeySet
		var err error
		if pending {
			row, err = q.GetPendingMachineSSHHostKeySet(ctx, request.UserMachineID)
		} else {
			row, err = q.GetActiveMachineSSHHostKeySet(ctx, request.UserMachineID)
		}
		if err == pgx.ErrNoRows {
			return ErrUnavailable
		}
		if err != nil {
			return err
		}
		if row.MachineGeneration != int64(request.MachineGeneration) {
			return ErrUnavailable
		}
		if _, err := q.ResolveMachineSSHUseAuthority(ctx, dbsqlc.ResolveMachineSSHUseAuthorityParams{MachineID: request.UserMachineID, UserID: request.ActorUserID, MachineGeneration: int64(request.MachineGeneration)}); err != nil {
			return authorityError(err)
		}
		result, err = loadHostKeySet(ctx, q, row)
		return err
	})
	return result, err
}

func loadHostKeySet(ctx context.Context, q *dbsqlc.Queries, row dbsqlc.MachineSshHostKeySet) (HostKeySet, error) {
	result, err := hostKeySetFromRow(row)
	if err != nil {
		return HostKeySet{}, err
	}
	members, err := q.ListMachineSSHHostKeysForSet(ctx, row.ID)
	if err != nil {
		return HostKeySet{}, err
	}
	result.Keys = make([]wire.PublicKey, 0, len(members))
	for _, member := range members {
		fingerprint, err := fingerprintFromBytes(member.Fingerprint)
		if err != nil {
			return HostKeySet{}, err
		}
		result.Keys = append(result.Keys, wire.PublicKey{Fingerprint: fingerprint, Algorithm: member.Algorithm, PublicKey: member.PublicKey})
	}
	return result, nil
}

func hostKeySetFromRow(row dbsqlc.MachineSshHostKeySet) (HostKeySet, error) {
	fingerprint, err := fingerprintFromBytes(row.SetFingerprint)
	if err != nil {
		return HostKeySet{}, err
	}
	return HostKeySet{ID: row.ID, UserMachineID: row.UserMachineID, MachineGeneration: uint64(row.MachineGeneration), ObservationGeneration: uint64(row.ObservationGeneration), Fingerprint: fingerprint, State: row.State, ReconciliationVersion: uint64(row.ReconciliationVersion), ObservedAt: row.ObservedAt, PromotedAt: nullTime(row.PromotedAt)}, nil
}

func machineTargetFromRow(row dbsqlc.MachineSshTarget) (MachineTarget, error) {
	if row.MachineGeneration <= 0 || row.TargetPort <= 0 || row.TargetPort > 65535 || row.ReconciliationVersion <= 0 || !ValidOSUser(row.OsUser) || row.CreatedAt.IsZero() || row.UpdatedAt.Before(row.CreatedAt) {
		return MachineTarget{}, ErrUnavailable
	}
	return MachineTarget{UserMachineID: row.UserMachineID, MachineGeneration: uint64(row.MachineGeneration), OSUser: row.OsUser, TargetPort: uint16(row.TargetPort), ReconciliationVersion: uint64(row.ReconciliationVersion), CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}, nil
}

func fingerprintFromBytes(value []byte) ([32]byte, error) {
	var result [32]byte
	if len(value) != len(result) {
		return result, fmt.Errorf("managed SSH authority contains an invalid fingerprint")
	}
	copy(result[:], value)
	return result, nil
}

func authorityError(err error) error {
	if err == pgx.ErrNoRows {
		return ErrUnavailable
	}
	return err
}

func conflictOnUnique(err error) error {
	if isSoleManagedSSHUniqueViolation(err) {
		return ErrConflict
	}
	return err
}

func isSoleManagedSSHUniqueViolation(err error) bool {
	for depth := 0; depth < 8 && err != nil; depth++ {
		if pgErr, ok := err.(*pgconn.PgError); ok {
			return pgErr != nil && pgErr.Code == "23505"
		}
		if _, ok := err.(interface{ Unwrap() []error }); ok || isNilError(err) {
			return false
		}
		wrapped, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = wrapped.Unwrap()
	}
	return false
}

func isNilError(err error) bool {
	value := reflect.ValueOf(err)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Ptr, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

func managedOperationHash(value any) [sha256.Size]byte {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic("managed SSH operation hash contains an unsupported value")
	}
	return sha256.Sum256(encoded)
}

func managedOperationReplay(ctx context.Context, q *dbsqlc.Queries, operationID, userID, kind string, requestHash [sha256.Size]byte) (*dbsqlc.ManagedSshOperation, error) {
	operation, err := q.GetManagedSSHOperationForUpdate(ctx, operationID)
	if err == pgx.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if operation.UserID != userID || operation.OperationKind != kind || !bytes.Equal(operation.RequestHash, requestHash[:]) {
		return nil, ErrConflict
	}
	return &operation, nil
}

func createManagedOperation(ctx context.Context, q *dbsqlc.Queries, operationID, userID, kind string, requestHash [sha256.Size]byte, resourceID string, revision uint64, now time.Time) error {
	if revision == 0 || revision > math.MaxInt64 {
		return wire.ErrInvalid
	}
	_, err := q.CreateManagedSSHOperation(ctx, dbsqlc.CreateManagedSSHOperationParams{
		OperationID: operationID, UserID: userID, OperationKind: kind, RequestHash: requestHash[:],
		ResourceID: resourceID, ResultRevision: int64(revision), CreatedAt: now,
	})
	return conflictOnUnique(err)
}

func nullTime(value sql.NullTime) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return value.Time
}

// releaseRetiredHostKeyOwner removes the claim a retired record holds on a host key, so the machine that
// now has that key can record it: a revoked, deleted or disconnected record of the same account. An offline one
// keeps it (offline until revoked; cloned images share host keys). Other accounts' records never hold it: keys are unique per account.
func releaseRetiredHostKeyOwner(ctx context.Context, q *dbsqlc.Queries, userID string, fingerprint []byte) (bool, error) {
	if err := q.DeleteRetiredMachineSSHHostKeys(ctx, dbsqlc.DeleteRetiredMachineSSHHostKeysParams{Fingerprint: fingerprint, UserID: userID}); err != nil {
		return false, err
	}
	released, err := q.DeleteRetiredMachineSSHHostKeyOwner(ctx, dbsqlc.DeleteRetiredMachineSSHHostKeyOwnerParams{Fingerprint: fingerprint, UserID: userID})
	return released > 0, err
}
