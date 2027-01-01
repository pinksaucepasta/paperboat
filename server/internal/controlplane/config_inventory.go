package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// ConfigRepositoryItem is a listed repository with how many machines use it (live assignments that pull
// from or push to it).
type ConfigRepositoryItem struct {
	dbsqlc.ControlConfigRepository
	MachineCount int
}

// repositoryInTeamSQL is whether a repository of $1 is for team %[1]s ("" is any): the team connected it, or a machine of the
// team syncs with it.
const repositoryInTeamSQL = `(%[1]s='' OR credential_capability IS NOT DISTINCT FROM '` + teamRepositoryCapability + `' AND authorization_ref=%[1]s
 OR EXISTS(SELECT 1 FROM paperboat.control_config_assignments a WHERE a.revoked_at IS NULL AND control_config_repositories.id IN (a.repository_id,a.push_repository_id) AND paperboat.workspace_sees_item($1,%[1]s,'machine',a.machine_id)))`

// tokenTeam is the team whose API token the request is made with, or "". A recipe's session is held to its recipe's repository.
func tokenTeam(ctx context.Context) string {
	if _, token := auth.APITokenFromContext(ctx); !token {
		return ""
	}
	pin, _ := workspace.Pinned(ctx)
	return pin.TeamID
}

// ownedRepository is the person's repository id. sql.ErrNoRows: not theirs, or not for the team whose API token asks.
func ownedRepository(ctx context.Context, store *db.DB, account, id string) (dbsqlc.ControlConfigRepository, error) {
	item, err := store.Queries().GetOwnedControlConfigRepository(ctx, dbsqlc.GetOwnedControlConfigRepositoryParams{ID: id, OwnerUserID: account})
	team := tokenTeam(ctx)
	if err != nil || team == "" {
		return item, err
	}
	var here bool
	if err = store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.control_config_repositories WHERE owner_user_id=$1 AND id=$2 AND `+fmt.Sprintf(repositoryInTeamSQL, "$3::text")+`)`, account, id, team).Scan(&here); err == nil && !here {
		err = sql.ErrNoRows
	}
	return item, err
}

func (s *ConfigAssignmentService) Repository(ctx context.Context, account, id string) (dbsqlc.ControlConfigRepository, error) {
	item, err := ownedRepository(ctx, s.store, account, id)
	if errors.Is(err, sql.ErrNoRows) {
		return item, ErrAssignmentForbidden
	}
	if err == nil {
		err = askRepositoryTeam(ctx, s.store, account, item)
	}
	return item, err
}
func (s *ConfigAssignmentService) RepositoryInventory(ctx context.Context, account, q, state, owner string, limit, offset int) ([]ConfigRepositoryItem, int, error) {
	if limit < 1 || limit > 200 || offset < 0 {
		return nil, 0, ErrAssignmentInvalid
	}
	predicate := ` FROM control_config_repositories WHERE owner_user_id=$1 AND state=CASE WHEN $3='' THEN 'active' ELSE $3 END
 AND ($2='' OR position(lower($2) in lower(display_name||' '||id||' '||provider))>0)
 AND ($4='' OR $4='mine' OR owner_user_id=$4)
 AND NOT (credential_capability IS NOT DISTINCT FROM '` + teamRepositoryCapability + `' AND EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=authorization_ref AND m.account_id=$1 AND m.active AND NOT team_member_sso_ok(m.team_id,$1)))
 AND ` + fmt.Sprintf(repositoryInTeamSQL, "$5::text")
	args := []any{account, q, state, owner, tokenTeam(ctx)}
	var total int
	if err := s.store.SQL().QueryRowContext(ctx, "SELECT count(*)"+predicate, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT id,
 (SELECT count(DISTINCT a.machine_id) FROM control_config_assignments a JOIN live_user_machines m ON m.id=a.machine_id
  WHERE a.revoked_at IS NULL AND (a.repository_id=control_config_repositories.id OR a.push_repository_id=control_config_repositories.id)
   AND ($5::text='' OR workspace_sees_item($1,$5,'machine',m.id)))::int`+
		predicate+" ORDER BY lower(display_name),id LIMIT $6 OFFSET $7", append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	ids := []string{}
	extras := map[string]ConfigRepositoryItem{}
	for rows.Next() {
		var id string
		var extra ConfigRepositoryItem
		if err = rows.Scan(&id, &extra.MachineCount); err != nil {
			rows.Close()
			return nil, 0, err
		}
		ids = append(ids, id)
		extras[id] = extra
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, 0, err
	}
	out := make([]ConfigRepositoryItem, 0, len(ids))
	for _, id := range ids {
		item, e := s.store.Queries().GetActiveControlConfigRepository(ctx, id)
		if e != nil {
			return nil, 0, e
		}
		if item.OwnerUserID != account {
			return nil, 0, ErrAssignmentForbidden
		}
		extra := extras[id]
		extra.ControlConfigRepository = item
		out = append(out, extra)
	}
	return out, total, nil
}
