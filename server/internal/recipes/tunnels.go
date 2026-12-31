package recipes

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/browseraccess"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/recipe"
)

// peopleOf are who the recipe lets open the tunnel made from the entry; none when it has no such entry any more.
func peopleOf(r recipe.Recipe, entry string) []string {
	if i := slices.IndexFunc(r.Tunnels, func(t recipe.Tunnel) bool { return t.Key() == entry }); i >= 0 {
		return r.Tunnels[i].Allow
	}
	return nil
}

// choosePeopleTx records the editor for each entry whose people the edit changes; the other entries keep who chose theirs.
func choosePeopleTx(ctx context.Context, tx *db.Tx, actor string, before Recipe, after recipe.Recipe) error {
	chosen := map[string]string{}
	for _, t := range after.Tunnels {
		if !slices.Equal(t.Allow, peopleOf(before.Recipe, t.Key())) {
			chosen[t.Key()] = actor
		}
	}
	if len(chosen) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE recipes SET people_by=people_by||$2::jsonb WHERE id=$1`, before.ID, chosen)
	return err
}

// LinkTunnel records that the machine made this tunnel from an entry of its recipe's "tunnels", and lets the people in whom
// the stored recipe names there, on the right of whoever chose them. The machine names only the tunnel and the entry, never a
// person. A repeat changes nothing.
func (s *Service) LinkTunnel(ctx context.Context, recipeID, machineID, tunnelID, entry string) error {
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.LockReads(ctx, tx); err != nil {
			return err
		}
		r, err := getTx(ctx, tx, recipeID, true)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(r.Recipe.Tunnels, func(t recipe.Tunnel) bool { return t.Key() == entry })
		if r.RevokedAt != nil || i < 0 {
			return ErrNotFound
		}
		// Only a tunnel this machine made, in the recipe's workspace, to the entry's target and under its name when it gives one.
		port, origin := r.Recipe.Tunnels[i].Origin()
		if port != 0 {
			origin = fmt.Sprintf("http://127.0.0.1:%d", port)
		}
		var peopleBy string
		err = tx.QueryRow(ctx, `SELECT coalesce(r.people_by->>$8::text,r.account_id) FROM tunnels t JOIN recipe_machines rm ON rm.machine_id=t.created_by_host_id AND rm.recipe_id=$3
		 JOIN recipes r ON r.id=rm.recipe_id
		 WHERE t.id=$1 AND t.created_by_host_id=$2 AND t.account_id=$4 AND coalesce(t.owner_team_id,'')=$5 AND t.deleted_at IS NULL AND ($6='' OR t.name=$6)
		 AND EXISTS(SELECT 1 FROM tunnel_routes o WHERE o.tunnel_id=t.id AND o.deleted_at IS NULL AND o.origin_scheme||'://'||o.origin_address=$7) FOR UPDATE OF t`,
			tunnelID, machineID, recipeID, r.AccountID, r.Workspace.TeamID, r.Recipe.Tunnels[i].Name, origin, entry).Scan(&peopleBy)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		linked, err := tx.Exec(ctx, `INSERT INTO recipe_tunnels(tunnel_id,recipe_id,entry) VALUES($1,$2,$3) ON CONFLICT (tunnel_id) DO NOTHING`, tunnelID, recipeID, entry)
		if err != nil || linked.RowsAffected() == 0 || len(r.Recipe.Tunnels[i].Allow) == 0 {
			return err
		}
		return browseraccess.SetRecipePeopleTx(ctx, tx, s.audit, peopleBy, tunnelID, r.Recipe.Tunnels[i].Allow, true, s.now().UTC())
	})
	if err != nil {
		return fmt.Errorf("link recipe tunnel: %w", err)
	}
	return nil
}

// followPeopleTx gives the tunnels made from the recipe their new people. Whoever the edit took off is out at once, also
// when the machine is offline.
func (s *Service) followPeopleTx(ctx context.Context, tx *db.Tx, actor string, before Recipe, after recipe.Recipe) error {
	rows, err := tx.Query(ctx, `SELECT rt.tunnel_id,rt.entry FROM recipe_tunnels rt JOIN tunnels t ON t.id=rt.tunnel_id WHERE rt.recipe_id=$1 AND t.deleted_at IS NULL ORDER BY rt.tunnel_id`, before.ID)
	if err != nil {
		return err
	}
	type made struct{ Tunnel, Entry string }
	tunnels, err := pgx.CollectRows(rows, pgx.RowToStructByPos[made])
	if err != nil {
		return err
	}
	for _, t := range tunnels {
		people := peopleOf(after, t.Entry)
		if slices.Equal(people, peopleOf(before.Recipe, t.Entry)) {
			continue
		}
		if err := browseraccess.SetRecipePeopleTx(ctx, tx, s.audit, actor, t.Tunnel, people, false, s.now().UTC()); err != nil {
			return err
		}
	}
	return nil
}

// followTagsTx gives the recipe's machines the tags the edit adds and takes the ones it drops. Tags the recipe never named
// stay. The caller holds teams.Lock.
func followTagsTx(ctx context.Context, tx *db.Tx, actor string, before Recipe, after recipe.Recipe) error {
	without := func(a, b []string) []string {
		return slices.DeleteFunc(slices.Clone(a), func(tag string) bool { return slices.Contains(b, tag) })
	}
	add, drop := without(after.Tags, before.Recipe.Tags), without(before.Recipe.Tags, after.Tags)
	if len(add)+len(drop) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, `SELECT m.id FROM recipe_machines rm JOIN live_user_machines m ON m.id=rm.machine_id WHERE rm.recipe_id=$1 ORDER BY m.id`, before.ID)
	if err != nil {
		return err
	}
	machines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	w := teams.Workspace{TeamID: before.Workspace.TeamID}
	if w.TeamID == "" {
		w.Owner = before.AccountID
	}
	return teams.ChangeRecipeMachineTagsTx(ctx, tx, w, actor, before.Name, machines, add, drop)
}
