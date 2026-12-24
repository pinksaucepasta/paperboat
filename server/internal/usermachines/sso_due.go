package usermachines

import "context"

// SSODue is whether the machine, tunnel or service (empty: none asked about) belongs to a team of the account's that
// waits for its SSO sign-in, so a refusal of it means that sign-in. The account's own machine and tunnel never do, and
// what no team of the account's has stays unknown to it.
func (s *Service) SSODue(ctx context.Context, account, machine, tunnel, service string) (due bool, err error) {
	err = s.db.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.teams t JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=$1 AND m.active
 WHERE t.sso_required AND t.deleted_at IS NULL AND NOT t.suspended AND NOT paperboat.team_member_sso_ok(t.team_id,$1) AND (
  EXISTS(SELECT 1 FROM paperboat.user_machines x WHERE x.id IN ($2,(SELECT n.machine_id FROM paperboat.machine_port_names n WHERE n.id=$4)) AND x.deleted_at IS NULL
   AND (x.owner_team_id=t.team_id OR (x.owner_team_id IS NULL AND x.user_id<>$1
    AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=x.id AND b.active))))
  OR EXISTS(SELECT 1 FROM paperboat.tunnels x WHERE x.id=$3 AND x.deleted_at IS NULL
   AND (x.owner_team_id=t.team_id OR (x.owner_team_id IS NULL AND x.account_id<>$1
    AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='tunnel' AND b.resource_id=x.id AND b.active))))
  OR EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.id=$4 AND n.owner_team_id=t.team_id)))`, account, machine, tunnel, service).Scan(&due)
	return due, err
}
