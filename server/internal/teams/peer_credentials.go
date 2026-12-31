package teams

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// revokePeerCredentialsFirst bumps the peer identities that removing team machines touches (CLI sessions and peer
// authority) in a short READ COMMITTED transaction before the serializable action, where those bumps would lose every
// retry to configuration requests (40001). machine "" means every live machine of the team. It revokes only if the
// action would be allowed (same checks, under the team row lock, in mutate's lock order); the action re-checks and stays
// the authority. If the action then fails, the credentials stay revoked: the safe side, and a retry completes it.
func (s *Service) revokePeerCredentialsFirst(ctx context.Context, account, team string, expected uint64, machine string, allowed func(context.Context, *db.Tx, Team, Member) error) error {
	if !validID(team) {
		return nil
	}
	return s.db.InReadCommittedTxUnderSessionLock(ctx, membershipLockKey, membershipLockSeed, func(ctx context.Context, tx *db.Tx) error {
		if err := LockTeam(ctx, tx, team); err != nil {
			return err
		}
		t, err := ReadTx(ctx, tx, team)
		if err != nil || t.Suspended {
			return nil
		}
		actor, err := check(t, account, expected)
		if err != nil || SSOGuardTx(ctx, tx, team, account) != nil || allowed(ctx, tx, t, actor) != nil {
			return nil
		}
		return RevokeTeamMachinesPeerCredentialsTx(ctx, tx, team, machine)
	})
}

// RevokeTeamMachinesPeerCredentialsTx locks the team's live machines (or the one named) and ends their CLI sessions and
// peer authority (db.RevokeMachinesPeerCredentialsTx). Account deletion runs it for the teams it deletes.
func RevokeTeamMachinesPeerCredentialsTx(ctx context.Context, tx *db.Tx, team, machine string) error {
	rows, err := tx.Query(ctx, `SELECT id FROM user_machines WHERE owner_team_id=$1 AND ($2='' OR id=$2) AND deleted_at IS NULL AND revoked_at IS NULL ORDER BY id FOR UPDATE`, team, machine)
	if err != nil {
		return err
	}
	machines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(machines) == 0 {
		return err
	}
	return db.RevokeMachinesPeerCredentialsTx(ctx, tx, machines, time.Now().UTC())
}
