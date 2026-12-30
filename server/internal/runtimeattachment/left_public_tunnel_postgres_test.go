package runtimeattachment

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
)

// A personal public tunnel stays on a machine that joins a team. The team's rule against public tunnels stops it there.
func TestATeamsDenyStopsAPersonalPublicTunnelLeftOnItsMachineOnPostgres(t *testing.T) {
	f, _, _, _ := engineTunnelOnBothEdges(t)
	f.controlSession(t)
	expect := func(what string, want bool) {
		t.Helper()
		decisions, err := ingressprojection.SQLIngressSource{DB: f.database, Quota: openQuota{}}.Edge(f.ctx, f.node, f.edge.ProcessEpoch)
		if err != nil {
			t.Fatal(err)
		}
		served := false
		for _, decision := range decisions {
			served = served || decision.Binding.RouteID == "route_"+f.prefix
		}
		if served != want {
			t.Errorf("%s: served=%v, want %v", what, served, want)
		}
	}
	expect("on a personal machine", true)

	team := "team-" + f.prefix
	t.Cleanup(func() {
		_, _ = f.database.SQL().ExecContext(f.ctx, `UPDATE user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
		for _, table := range []string{"workspace_policies", "team_resource_bindings", "team_members", "billing_workspaces", "teams"} {
			_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM `+table+` WHERE team_id=$1`, team)
		}
	})
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, f.account)
	f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, f.account)
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, team, f.machine, f.account)
	f.exec(t, `INSERT INTO workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:x')`, team)
	f.exec(t, `UPDATE user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, team)
	expect("on the team's machine", true)

	f.exec(t, `INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,1,true,'all','','all_machines','','public_tunnel',int4range(1,65535,'[]') FROM workspace_policies WHERE team_id=$1`, team)
	expect("under the team's rule against public tunnels", false)
}
