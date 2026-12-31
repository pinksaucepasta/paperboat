package usermachines

import (
	"context"

	"database/sql"
	"errors"
	"github.com/jackc/pgx/v5"
	"strings"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// ReplaceRetiredMachineTx removes the disconnected or revoked record of a computer that was
// added again. The caller has already proved it is the same computer (the new machine reports
// SSH host keys the retired record owned) and that both records belong to userID.
//
// The removal is the normal machine removal: the ENV fence, peer authority, host-key claims,
// sessions and control credentials of the retired record are released, and its audit history
// stays (the row is soft-deleted and audit events are separate). The new machine then takes the
// exact name the retired record held when it only got a numbered variant of it.
func (s *Service) ReplaceRetiredMachineTx(ctx context.Context, tx *db.Tx, userID, retiredID, replacementID string) error {
	_, err := s.replaceMachineTx(ctx, tx, userID, retiredID, replacementID, true)
	return err
}

// ErrReplacementTeamMismatch refuses a replacement across ownership scopes: a team's record never replaces a personal
// one or another team's.
var ErrReplacementTeamMismatch = errors.New("a machine record can only replace one in the same ownership scope")

// ErrAlreadyReplaced reports that another machine already took over the old record, so this replacement did not
// happen. A retry by the machine that did replace it is still a no-op success.
var ErrAlreadyReplaced = errors.New("the old machine record was already replaced by another machine")

// ReplaceMachine is the cutover of pb reset: pb pair calls it with the new machine's session once the new
// runtime is verified (signed configuration fetched, daemon bound), and only then is the old record of the
// same computer removed. A reset or pairing that fails earlier leaves the old record untouched
// (make-before-break). The replacement takes the old record's local address and exact name in the same
// transaction. The caller is the account owner, who may remove the old record anyway, so its state is not
// checked; an old record that is already gone is a no-op, so a retry after a lost answer succeeds.
// Prior art: Tailscale RegisterRequest.OldNodeKey (tailcfg/tailcfg.go) re-keys the same node, which keeps its address.
func (s *Service) ReplaceMachine(ctx context.Context, userID, retiredID, replacementID string) error {
	retiredID, replacementID = strings.TrimSpace(retiredID), strings.TrimSpace(replacementID)
	if retiredID == "" || replacementID == "" || retiredID == replacementID {
		return ErrNotFound
	}
	var replaced bool
	if err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil { // before the machines' rows, as every writer of a team
			return err
		}
		var err error
		replaced, err = s.replaceMachineTx(ctx, tx, userID, retiredID, replacementID, false)
		return err
	}); errors.Is(err, ErrReplacementTeamMismatch) {
		return s.nameSSORefusal(ctx, userID, retiredID, err)
	} else if err != nil || !replaced {
		return err
	}
	return s.RevokeUserMachineSessions(ctx, retiredID, "user_machine_deleted")
}

// replaceMachineTx removes retiredID in favour of replacementID. onlyRetired keeps a live record (the
// implicit host-key path); it reports whether a record was removed.
func (s *Service) replaceMachineTx(ctx context.Context, tx *db.Tx, userID, retiredID, replacementID string, onlyRetired bool) (bool, error) {
	if retiredID == "" || replacementID == "" || retiredID == replacementID {
		return false, nil
	}
	if err := tx.Queries().LockUserMachineAliases(ctx, userID); err != nil {
		return false, err
	}
	retired, err := tx.Queries().GetUserMachineForRemoval(ctx, dbsqlc.GetUserMachineForRemovalParams{ID: retiredID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		// Already removed, or not this account's record. Removed by another machine's cutover is an error for
		// this one; a retry by the machine that replaced it, or an unknown record, stays a no-op.
		if !onlyRetired {
			var taker string
			err := tx.QueryRow(ctx, `SELECT resource_id FROM paperboat.audit_events WHERE event_type='machine.replaced' AND actor_user_id=$1 AND starts_with(idempotency_key,$2) LIMIT 1`,
				userID, "machine.replaced:"+retiredID+":").Scan(&taker)
			if err == nil && taker != replacementID {
				return false, ErrAlreadyReplaced
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) && !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
		}
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// Only a retired record is replaced: removed, revoked or disconnected. An offline one may only be cut off from
	// Paperboat (offline until revoked), and host keys do not prove the same computer: cloned images share them.
	// A live machine is never removed.
	if onlyRetired && retired.State != "disconnected" && retired.State != "revoked" {
		return false, nil
	}
	replacement, err := tx.Queries().GetUserMachineForRemoval(ctx, dbsqlc.GetUserMachineForRemovalParams{ID: replacementID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) && !onlyRetired {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	// A fresh computer is somebody's own first. Whoever may install the team's machine again puts it in the old one's
	// place; host keys alone (onlyRetired) do not: a cloned image has them too.
	joins := !onlyRetired && retired.OwnerTeamID.Valid && !replacement.OwnerTeamID.Valid
	if joins {
		if _, err := mayInstallTx(ctx, tx, userID, retired); errors.Is(err, ErrMachineIdentityConflict) {
			joins = false
		} else if err != nil {
			return false, err
		}
	}
	if retired.OwnerTeamID != replacement.OwnerTeamID && !joins {
		if onlyRetired {
			return false, nil
		}
		return false, ErrReplacementTeamMismatch
	}
	if retired.OwnerTeamID.Valid {
		// Team names are unique per team and the alias trigger locks the team; take the same lock first so a
		// concurrent enrollment of the name waits instead of failing this transaction with a unique violation.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "team:"+retired.OwnerTeamID.String); err != nil {
			return false, err
		}
	}
	if err := s.revokeUserMachineControlTx(ctx, tx, userID, retired, true); err != nil {
		return false, err
	}
	if err := s.auditReplacedTx(ctx, tx, userID, retired, replacement.ID); err != nil {
		return false, err
	}
	if joins {
		if replacement, err = moveToTeamOfTx(ctx, tx, userID, retired, replacement); err != nil {
			return false, err
		}
	}
	if err := adoptControlSyncLease(ctx, tx, retired.ID, replacement.ID); err != nil {
		return false, err
	}
	// The explicit cutover (pb pair after a reset) keeps the exact name whatever the new record was called; the
	// implicit host-key path only reclaims a name the new record got as a numbered variant of it.
	if replacement.Alias != retired.Alias && (!onlyRetired || isNumberedVariant(replacement.Alias, retired.Alias)) {
		// Part of the replacement, on the row locked above: RenameUserMachine would refuse a suspended team's.
		// A name another machine or a service took since the old record gave it up stays theirs.
		if _, err := tx.Exec(ctx, `UPDATE paperboat.user_machines m SET alias=$2,updated_at=now(),version=version+1 WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM paperboat.workspace_names
 WHERE name=lower($2) AND workspace=CASE WHEN m.owner_team_id IS NULL THEN m.user_id ELSE 'team:'||m.owner_team_id END)`, replacement.ID, retired.Alias); err != nil {
			return false, err
		}
	}
	// The replacement's host keys were refused while the old record held them; wake it (it listens to machine_access)
	// so it publishes them now instead of at its next retry.
	if err := machineevents.Publish(ctx, tx, []string{replacement.ID}, machineevents.TopicMachineAccess); err != nil {
		return false, err
	}
	return true, nil
}

// moveToTeamOfTx moves replacement, userID's own machine, into the team of the removed record it replaces, under its name.
func moveToTeamOfTx(ctx context.Context, tx *db.Tx, userID string, retired, replacement dbsqlc.UserMachine) (dbsqlc.UserMachine, error) {
	if err := teams.TakeOverMachineTx(ctx, tx, userID, retired.OwnerTeamID.String, replacement.ID, retired.Alias); err != nil {
		return replacement, err
	}
	return tx.Queries().GetUserMachineForUpdate(ctx, dbsqlc.GetUserMachineForUpdateParams{ID: replacement.ID, UserID: userID})
}

// adoptControlSyncLease gives the replacement the retired record's local address lease (the
// 127.100.x.y slot users paste into connection strings), so a computer keeps its address across
// a reset or reinstall. The replacement's own, freshly allocated lease is released.
func adoptControlSyncLease(ctx context.Context, tx *db.Tx, retiredID, replacementID string) error {
	// Leases are keyed by (account, machine): the replacement's own leases in the accounts that held the retired
	// record go, and the retired record's leases move to it, so no account's address changes and no other
	// account's lease with the same slot is touched.
	// The retired record's leases are locked first, as concurrent recoveries of one machine take the same path;
	// without any, the replacement keeps its own.
	var held int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM paperboat.control_sync_leases WHERE machine_id=$1 FOR UPDATE) locked`, retiredID).Scan(&held); err != nil {
		return err
	}
	if held == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `DELETE FROM paperboat.control_sync_leases r WHERE r.machine_id=$2
 AND EXISTS(SELECT 1 FROM paperboat.control_sync_leases o WHERE o.machine_id=$1 AND o.account_id=r.account_id)`, retiredID, replacementID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE paperboat.control_sync_leases SET machine_id=$2 WHERE machine_id=$1`, retiredID, replacementID)
	return err
}

// isNumberedVariant reports whether alias is name with the "-N" suffix a fresh enrollment gets
// when name was already taken.
func isNumberedVariant(alias, name string) bool {
	for ordinal := 1; ordinal <= maxAliasOrdinal; ordinal++ {
		if machinealias.Candidate(name, ordinal) == alias {
			return true
		}
	}
	return false
}

func (s *Service) auditReplacedTx(ctx context.Context, tx *db.Tx, userID string, retired dbsqlc.UserMachine, replacementID string) error {
	return s.audit.WriteTx(ctx, tx, audit.Event{ActorUserID: userID, ActorType: audit.ActorUser, EventType: "machine.replaced", ResourceType: "user_machine", ResourceID: replacementID, IdempotencyKey: "machine.replaced:" + retired.ID + ":" + replacementID, Metadata: map[string]any{"replaced_machine_id": retired.ID, "alias": retired.Alias}})
}

// retireForFreshEnrollmentTx honours a pairing's replaces_machine_id hint when a fresh machine is
// about to be created and the old record is already retired (removed in the dashboard, or revoked).
// A record that may still work is replaced only after the new machine is verified (ReplaceMachine).
// The hint is a request, never authority: only a retired (disconnected, revoked or already removed)
// personal record of the same account is acted on, or a retired one of a team whose machines the account
// manages; anything else, including live machines, other accounts' records and unknown ids, is ignored.
// A record that is not yet removed is removed first, which frees its exact name. It returns the retired record,
// whose local address the new machine adopts, and whose place in its team.
func (s *Service) retireForFreshEnrollmentTx(ctx context.Context, tx *db.Tx, userID, hint, newID string) (retired dbsqlc.UserMachine, err error) {
	hint = strings.TrimSpace(hint)
	if hint == "" || hint == newID {
		return dbsqlc.UserMachine{}, nil
	}
	var state string
	var team sql.NullString
	var removed bool
	err = tx.QueryRow(ctx, `SELECT state,owner_team_id,deleted_at IS NOT NULL FROM paperboat.user_machines
		WHERE id=$1 AND (owner_team_id IS NULL AND user_id=$2 OR owner_team_id IS NOT NULL AND paperboat.machine_management_allowed($2,id)) FOR UPDATE`, hint, userID).Scan(&state, &team, &removed)
	if errors.Is(err, pgx.ErrNoRows) || errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.UserMachine{}, nil
	}
	if err != nil {
		return dbsqlc.UserMachine{}, err
	}
	if removed {
		return dbsqlc.UserMachine{ID: hint}, nil
	}
	if state != "disconnected" && state != "revoked" {
		return dbsqlc.UserMachine{}, nil
	}
	if err := tx.Queries().LockUserMachineAliases(ctx, userID); err != nil {
		return dbsqlc.UserMachine{}, err
	}
	retired, err = tx.Queries().GetUserMachineForUpdate(ctx, dbsqlc.GetUserMachineForUpdateParams{ID: hint, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return dbsqlc.UserMachine{}, nil
	}
	if err != nil {
		return dbsqlc.UserMachine{}, err
	}
	if team.Valid {
		// Names are unique in the team: the lock replaceMachineTx takes for the same reason.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "team:"+team.String); err != nil {
			return dbsqlc.UserMachine{}, err
		}
	}
	if err := s.revokeUserMachineControlTx(ctx, tx, userID, retired, true); err != nil {
		return dbsqlc.UserMachine{}, err
	}
	return retired, nil
}

// finishFreshReplacementTx runs once the replacement exists: it takes over the retired record's
// local address and records the replacement in the audit history.
func (s *Service) finishFreshReplacementTx(ctx context.Context, tx *db.Tx, userID, retiredID string, replacement dbsqlc.UserMachine) error {
	if err := adoptControlSyncLease(ctx, tx, retiredID, replacement.ID); err != nil {
		return err
	}
	return s.auditReplacedTx(ctx, tx, userID, dbsqlc.UserMachine{ID: retiredID, Alias: replacement.Alias}, replacement.ID)
}

// heldByReplacedRecord reports whether alias is the name of the record this pairing replaces: the reset computer
// coming back under its own typed name (pb reset, then pb pair --name). That is no conflict: the new machine gets a
// numbered name and the cutover (ReplaceMachine) gives it the exact one, as before 64e96e6cf1 refused every typed
// name that is taken.
func heldByReplacedRecord(ctx context.Context, tx *db.Tx, userID, alias, replaces string) (bool, error) {
	replaces, alias = strings.TrimSpace(replaces), strings.TrimSpace(alias)
	if replaces == "" || alias == "" {
		return false, nil
	}
	var held bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM paperboat.user_machines WHERE id=$1 AND paperboat.machine_management_allowed($2,id)
		AND deleted_at IS NULL AND lower(alias)=lower($3))`, replaces, userID, alias).Scan(&held)
	return held, err
}
