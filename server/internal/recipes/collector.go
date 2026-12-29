package recipes

import (
	"context"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// collectBatch bounds one collector pass.
const collectBatch = 100

// CollectMachines removes recipe machines that are due, as Headscale's ephemeral collector does
// (headscale/hscontrol/app.go): remove_after_offline counts from when a machine was last seen
// and is cancelled while it is online, so a live machine is never removed for being offline;
// machine_lifetime (remove_at) removes it either way; a revoked recipe's machines go too.
// A machine set up by a team recipe is created in the creator's Personal workspace and shared
// into the team: if it is still held by Personal (owner_team_id IS NULL), expiry removes it
// from the recipe's team only; otherwise it goes through the pb machine revoke path. A periodic
// worker calls it every minute.
func (s *Service) CollectMachines(ctx context.Context) error {
	sqlDB := s.db.SQL()
	if _, err := sqlDB.ExecContext(ctx, `UPDATE paperboat.recipe_machines rm SET offline_remove_at=coalesce(m.last_seen_at, now()) + r.remove_after_offline
	 FROM paperboat.user_machines m, paperboat.recipes r
	 WHERE rm.machine_id=m.id AND r.id=rm.recipe_id AND r.remove_after_offline IS NOT NULL AND NOT m.online AND rm.offline_remove_at IS NULL`); err != nil {
		return fmt.Errorf("schedule offline recipe machines: %w", err)
	}
	if _, err := sqlDB.ExecContext(ctx, `UPDATE paperboat.recipe_machines rm SET offline_remove_at=NULL
	 FROM paperboat.user_machines m WHERE rm.machine_id=m.id AND m.online AND rm.offline_remove_at IS NOT NULL`); err != nil {
		return fmt.Errorf("cancel removal of online recipe machines: %w", err)
	}
	rows, err := sqlDB.QueryContext(ctx, `SELECT m.id, m.user_id, rm.recipe_id, coalesce(r.team_id,''), coalesce(m.owner_team_id,'') FROM paperboat.recipe_machines rm
	 JOIN paperboat.live_user_machines m ON m.id=rm.machine_id JOIN paperboat.recipes r ON r.id=rm.recipe_id
	 WHERE rm.remove_at <= now() OR (rm.offline_remove_at <= now() AND NOT m.online) OR r.revoked_at IS NOT NULL
	 ORDER BY rm.machine_id LIMIT $1`, collectBatch)
	if err != nil {
		return fmt.Errorf("list due recipe machines: %w", err)
	}
	type due struct{ machine, account, recipe, recipeTeam, ownerTeam string }
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.machine, &d.account, &d.recipe, &d.recipeTeam, &d.ownerTeam); err != nil {
			rows.Close()
			return err
		}
		list = append(list, d)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	var errs []error
	for _, d := range list {
		if d.recipeTeam != "" && d.ownerTeam == "" {
			if err := s.removeFromTeam(ctx, d.recipe, d.recipeTeam, d.machine); err != nil {
				errs = append(errs, fmt.Errorf("unshare recipe machine %s from team %s: %w", d.machine, d.recipeTeam, err))
			}
			continue
		}
		if err := s.remove(ctx, d.account, d.machine); err != nil {
			errs = append(errs, fmt.Errorf("remove recipe machine %s: %w", d.machine, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) removeFromTeam(ctx context.Context, recipeID, teamID, machineID string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		// Recheck inside the transaction in case the machine came back online or moved into the team.
		var stillDue bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(
			SELECT 1 FROM recipe_machines rm
			JOIN live_user_machines m ON m.id=rm.machine_id
			JOIN recipes r ON r.id=rm.recipe_id
			WHERE rm.machine_id=$1 AND rm.recipe_id=$2 AND r.team_id=$3 AND m.owner_team_id IS NULL
			  AND (rm.remove_at <= now() OR (rm.offline_remove_at <= now() AND NOT m.online) OR r.revoked_at IS NOT NULL)
		)`, machineID, recipeID, teamID).Scan(&stillDue); err != nil || !stillDue {
			return err
		}
		if err := teams.UnshareMachineTx(ctx, tx, teamID, machineID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE cli_client_sessions SET state='revoked',revoked_at=now(),revocation_reason='recipe_expired',version=version+1
		 WHERE recipe_id=$1 AND user_machine_id=$2 AND state='active'`, recipeID, machineID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM recipe_machine_keys WHERE machine_id=$1 AND recipe_id=$2`, machineID, recipeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM recipe_machines WHERE machine_id=$1 AND recipe_id=$2`, machineID, recipeID)
		return err
	})
}
