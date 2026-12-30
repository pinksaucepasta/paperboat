package usermachines

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// SSOSubject is what a refused request was about: a machine, tunnel, service, terminal session, environment or the team it chose; empty for none.
type SSOSubject struct{ Machine, Tunnel, Service, Session, Environment, Team string }

// SSODue names the team of the account's that the subject is, or belongs to, and that
// waits for its company sign-in, so a refusal of it means that sign-in; empty when none does. The account's own machine and tunnel never do, nor
// what another team shares with it whose sign-in stands, and what no team of the account's has stays unknown to it.
func (s *Service) SSODue(ctx context.Context, account string, subject SSOSubject) (team string, err error) {
	err = s.db.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT t.team_id FROM paperboat.teams t JOIN paperboat.team_members m ON m.team_id=t.team_id AND m.account_id=$1 AND m.active
 WHERE t.sso_required AND t.deleted_at IS NULL AND NOT t.suspended AND NOT paperboat.team_member_sso_ok(t.team_id,$1) AND (t.team_id=$5 OR
  EXISTS(SELECT 1 FROM paperboat.user_machines x WHERE (x.id IN ($2,(SELECT n.machine_id FROM paperboat.machine_port_names n WHERE n.id=$4)) OR x.environment_id=$7) AND x.deleted_at IS NULL
   AND (x.owner_team_id=t.team_id OR (x.owner_team_id IS NULL AND x.user_id<>$1
    AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='machine' AND b.resource_id=x.id AND b.active)
    AND NOT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings o JOIN paperboat.team_members om ON om.team_id=o.team_id AND om.account_id=$1 AND om.active
     WHERE o.resource_kind='machine' AND o.resource_id=x.id AND o.active AND paperboat.team_paid_entitled(o.team_id) AND paperboat.team_member_sso_ok(o.team_id,$1)))))
  OR EXISTS(SELECT 1 FROM paperboat.tunnels x WHERE x.id=$3 AND x.deleted_at IS NULL
   AND (x.owner_team_id=t.team_id OR (x.owner_team_id IS NULL AND x.account_id<>$1
    AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='tunnel' AND b.resource_id=x.id AND b.active)
    AND NOT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings o JOIN paperboat.team_members om ON om.team_id=o.team_id AND om.account_id=$1 AND om.active
     WHERE o.resource_kind='tunnel' AND o.resource_id=x.id AND o.active AND paperboat.team_paid_entitled(o.team_id) AND paperboat.team_member_sso_ok(o.team_id,$1)))))
  OR EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.id=$4 AND n.owner_team_id=t.team_id)
  OR EXISTS(SELECT 1 FROM paperboat.user_machine_terminal_sessions x WHERE x.id=$6 AND x.deleted_at IS NULL
   AND (x.owner_team_id=t.team_id OR (x.owner_account<>$1
    AND EXISTS(SELECT 1 FROM paperboat.team_resource_bindings b WHERE b.team_id=t.team_id AND b.resource_kind='terminal_session' AND b.resource_id=x.id AND b.active)
    AND NOT EXISTS(SELECT 1 FROM paperboat.team_resource_bindings o JOIN paperboat.team_members om ON om.team_id=o.team_id AND om.account_id=$1 AND om.active
     WHERE o.resource_kind='terminal_session' AND o.resource_id=x.id AND o.active AND paperboat.team_paid_entitled(o.team_id) AND paperboat.team_member_sso_ok(o.team_id,$1)))))) ORDER BY t.team_id=$5 DESC,t.team_id LIMIT 1),'')`,
		account, subject.Machine, subject.Tunnel, subject.Service, subject.Team, subject.Session, subject.Environment).Scan(&team)
	return team, err
}

// nameSSORefusal is teams.ErrSSORequired when refused, setup's or pairing's refusal of a team's machine, only means that
// the account's sign-in there is due. Those routes name no machine, so the HTTP layer cannot ask.
func (s *Service) nameSSORefusal(ctx context.Context, account, machine string, refused error) error {
	team, err := s.SSODue(ctx, account, SSOSubject{Machine: machine})
	if err != nil {
		return err
	}
	if team != "" {
		return teams.ErrSSORequired
	}
	return refused
}
