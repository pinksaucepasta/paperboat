package controlplane

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
)

// ConfigRepositoryItem is a listed repository with how many machines use it (live assignments that pull
// from or push to it).
type ConfigRepositoryItem struct {
	dbsqlc.ControlConfigRepository
	MachineCount int
}

func (s *ConfigAssignmentService) Repository(ctx context.Context, account, id string) (dbsqlc.ControlConfigRepository, error) {
	item, err := s.store.Queries().GetOwnedControlConfigRepository(ctx, dbsqlc.GetOwnedControlConfigRepositoryParams{ID: id, OwnerUserID: account})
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
 AND NOT (credential_capability IS NOT DISTINCT FROM '` + teamRepositoryCapability + `' AND EXISTS(SELECT 1 FROM team_members m WHERE m.team_id=authorization_ref AND m.account_id=$1 AND m.active AND NOT team_member_sso_ok(m.team_id,$1)))`
	args := []any{account, q, state, owner}
	var total int
	if err := s.store.SQL().QueryRowContext(ctx, "SELECT count(*)"+predicate, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.store.SQL().QueryContext(ctx, `SELECT id,
 (SELECT count(DISTINCT a.machine_id) FROM control_config_assignments a JOIN live_user_machines m ON m.id=a.machine_id
  WHERE a.revoked_at IS NULL AND (a.repository_id=control_config_repositories.id OR a.push_repository_id=control_config_repositories.id))::int`+
		predicate+" ORDER BY lower(display_name),id LIMIT $5 OFFSET $6", append(args, limit, offset)...)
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
