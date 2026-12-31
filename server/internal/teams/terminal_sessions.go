package teams

import (
	"context"
	"database/sql"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// ErrTerminalSharingRefused is a share the workspace policy's terminal_sharing forbids.
var ErrTerminalSharingRefused = errors.New("the workspace policy does not allow this terminal sharing")

// CheckTerminalSharingTx refuses sharing the terminal with people who sign in (a team, "" for named ones), or with anyone
// who has its code, where terminal_sharing forbids it.
func CheckTerminalSharingTx(ctx context.Context, tx *db.Tx, session, team string, code bool) error {
	var mode string
	if err := tx.QueryRow(ctx, `SELECT terminal_sharing_mode($1,terminal_policy_teams($1)||array_remove(ARRAY[$2::text],''))`, session, team).Scan(&mode); err != nil {
		return err
	}
	if mode == policy.RecordingSharingOff || code && mode != policy.RecordingSharingAnyone {
		return ErrTerminalSharingRefused
	}
	return nil
}

func (s *Service) GrantTerminalSession(ctx context.Context, account, team string, r TerminalSessionGrantRequest) (Team, error) {
	if !validID(r.TerminalSessionID) || (r.Active && r.RuntimeGeneration < 1) || (r.Audience != "all_members" && r.Audience != "selected_member") || (r.Role != "viewer" && r.Role != "interactive") || (r.Audience == "all_members" && r.AccountID != "") || (r.Audience == "selected_member" && !validID(r.AccountID)) {
		return Team{}, ErrInvalid
	}
	return s.mutate(ctx, account, team, r.OperationID, "terminal_session_grant", r.ExpectedGeneration, r, func(ctx context.Context, tx *db.Tx, t Team, _ Member) error {
		// The process generation is read here, under the team lock and a lock on the session row: a host report that
		// stores a newer one either lands first (and this share is refused) or waits for it and then ends it.
		var owner string
		var reported sql.NullInt64
		err := tx.QueryRow(ctx, `SELECT owner_account,runtime_generation FROM user_machine_terminal_sessions WHERE id=$1 AND deleted_at IS NULL FOR SHARE`, r.TerminalSessionID).Scan(&owner, &reported)
		if err == pgx.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if owner != account {
			return ErrForbidden
		}
		if r.Active && (!reported.Valid || uint64(reported.Int64) != r.RuntimeGeneration) {
			return ErrTerminalProcessChanged
		}
		if r.Active {
			if err = CheckTerminalSharingTx(ctx, tx, r.TerminalSessionID, team, false); err != nil {
				return err
			}
		}
		if r.Audience == "selected_member" {
			if _, ok := member(t, r.AccountID); !ok {
				return ErrForbidden
			}
		}
		var boundElsewhere bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_resource_bindings WHERE resource_kind='terminal_session' AND resource_id=$1 AND team_id<>$2 AND active)`, r.TerminalSessionID, team).Scan(&boundElsewhere); err != nil {
			return err
		}
		if boundElsewhere {
			return ErrConflict
		}
		var existingOwner string
		var existingActive bool
		var existingProcess sql.NullInt64
		err = tx.QueryRow(ctx, `SELECT owner_account,active,terminal_process_generation FROM team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, team, r.TerminalSessionID).Scan(&existingOwner, &existingActive, &existingProcess)
		if err == pgx.ErrNoRows {
			if err = CheckResourceCapTx(ctx, tx, team, "terminal_session"); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation,terminal_process_generation) VALUES($1,'terminal_session',$2,$3,true,1,$4)`, team, r.TerminalSessionID, account, r.RuntimeGeneration)
		} else if err != nil {
			return err
		} else if existingOwner != account {
			return ErrForbidden
		} else if r.Active && (!existingActive || !existingProcess.Valid || uint64(existingProcess.Int64) != r.RuntimeGeneration) {
			_, err = tx.Exec(ctx, `UPDATE team_resource_bindings SET active=true,generation=generation+1,terminal_process_generation=$3 WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2`, team, r.TerminalSessionID, r.RuntimeGeneration)
			if err == nil {
				_, err = tx.Exec(ctx, `DELETE FROM team_terminal_session_grants WHERE team_id=$1 AND terminal_session_id=$2`, team, r.TerminalSessionID)
			}
		}
		if err != nil {
			return err
		}
		if r.Audience == "all_members" {
			_, err = tx.Exec(ctx, `INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,role,active) VALUES($1,$2,'all_members',$3,$4) ON CONFLICT(team_id,terminal_session_id) WHERE audience='all_members' DO UPDATE SET role=EXCLUDED.role,active=EXCLUDED.active,generation=team_terminal_session_grants.generation+1`, team, r.TerminalSessionID, r.Role, r.Active)
		} else {
			_, err = tx.Exec(ctx, `INSERT INTO team_terminal_session_grants(team_id,terminal_session_id,audience,account_id,role,active) VALUES($1,$2,'selected_member',$3,$4,$5) ON CONFLICT(team_id,terminal_session_id,account_id) WHERE audience='selected_member' DO UPDATE SET role=EXCLUDED.role,active=EXCLUDED.active,generation=team_terminal_session_grants.generation+1`, team, r.TerminalSessionID, r.AccountID, r.Role, r.Active)
		}
		return err
	})
}

func (s *Service) EndTerminalSessionSharing(ctx context.Context, account, team, session, operation string, expected uint64) (Team, error) {
	r := TerminalSessionGrantRequest{OperationID: operation, ExpectedGeneration: expected, TerminalSessionID: session}
	return s.mutate(ctx, account, team, operation, "terminal_session_end", expected, r, func(ctx context.Context, tx *db.Tx, _ Team, _ Member) error {
		var owner string
		err := tx.QueryRow(ctx, `SELECT owner_account FROM team_resource_bindings WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2 AND active`, team, session).Scan(&owner)
		if err == pgx.ErrNoRows {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if owner != account {
			return ErrForbidden
		}
		_, err = tx.Exec(ctx, `UPDATE team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND resource_kind='terminal_session' AND resource_id=$2 AND active`, team, session)
		return err
	})
}

func (s *Service) RemoveTerminalParticipant(ctx context.Context, account, team, session, target, operation string, expected uint64) (Team, error) {
	return s.GrantTerminalSession(ctx, account, team, TerminalSessionGrantRequest{OperationID: operation, ExpectedGeneration: expected, TerminalSessionID: session, Audience: "selected_member", AccountID: target, Role: "viewer", Active: false})
}

// ResolveTerminalSession returns an exact current shared-session decision.
// An inactive selected grant is a deliberate exclusion from an all-member grant.
func (s *Service) ResolveTerminalSession(ctx context.Context, account, session string) (TerminalSessionDecision, error) {
	return s.ResolveTerminalSessionInTeam(ctx, account, session, "")
}

// ResolveTerminalSessionInTeam resolves a shared session in the requested team
// when team is nonempty. The team filter prevents a workspace selection from
// falling back to another team that happens to grant the same terminal.
// terminal_session_role decides, as everywhere: a share ends with its owner's own right to the terminal. A share that
// waits for the account's SSO sign-in in its team is ErrSSORequired, as naming that team's workspace is.
func (s *Service) ResolveTerminalSessionInTeam(ctx context.Context, account, session, team string) (TerminalSessionDecision, error) {
	var out TerminalSessionDecision
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := LockReads(ctx, tx); err != nil {
			return err
		}
		var signedIn bool
		err := tx.QueryRow(ctx, `SELECT d.* FROM (
		 SELECT b.team_id,b.resource_id,coalesce(terminal_session_role($1,$2),'') AS role,'machine'::text,s.user_machine_id,s.user_machine_id,s.owner_account,t.generation,m.membership_generation,b.generation,
		  CASE WHEN selected.account_id IS NOT NULL THEN selected.generation ELSE all_grant.generation END,b.terminal_process_generation,team_member_sso_ok(b.team_id,$1) AS signed_in
		 FROM user_machine_terminal_sessions s JOIN team_resource_bindings b ON b.resource_kind='terminal_session' AND b.resource_id=s.id AND b.owner_account=s.owner_account AND b.active
		 JOIN teams t USING(team_id) JOIN team_members m ON m.team_id=b.team_id AND m.account_id=$1 AND m.active
		 LEFT JOIN team_terminal_session_grants selected ON selected.team_id=b.team_id AND selected.terminal_session_id=b.resource_id AND selected.audience='selected_member' AND selected.account_id=$1
		 LEFT JOIN team_terminal_session_grants all_grant ON all_grant.team_id=b.team_id AND all_grant.terminal_session_id=b.resource_id AND all_grant.audience='all_members'
		 WHERE s.id=$2 AND s.deleted_at IS NULL AND t.deleted_at IS NULL AND team_paid_entitled(b.team_id) AND ($3='' OR b.team_id=$3)
		  AND CASE WHEN selected.account_id IS NOT NULL THEN selected.active ELSE all_grant.active END
		) d WHERE d.role IN ('viewer','interactive') OR d.role='' AND NOT d.signed_in ORDER BY d.signed_in DESC,d.team_id LIMIT 1`, account, session, team).Scan(&out.TeamID, &out.SessionID, &out.Role, &out.TargetKind, &out.TargetID, &out.MachineID, &out.OwnerAccount, &out.TeamGeneration, &out.MembershipGeneration, &out.BindingGeneration, &out.GrantGeneration, &out.ProcessGeneration, &signedIn)
		if err == nil && !signedIn {
			return ErrSSORequired
		}
		return err
	})
	if terminalSessionNoRows(err) {
		return out, ErrNotFound
	}
	return out, err
}

func terminalSessionNoRows(err error) bool {
	return err == pgx.ErrNoRows || err == sql.ErrNoRows
}
