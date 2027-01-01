package runtimeattachment

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/ingressprojection"
)

// The edge serves a team's tunnel on after the account of whoever added its machine, and made the tunnel, ended; on a personal machine it stops.
func TestTheEdgeServesATeamsTunnelAfterTheAddersAccountEndedOnPostgres(t *testing.T) {
	f, tunnel, _, _ := engineTunnelOnBothEdges(t)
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
	ended := func(status string) { f.exec(t, `UPDATE users SET status=$2 WHERE id=$1`, f.account, status) }
	expect("a person's own", true)
	ended("deleted")
	expect("a person's own, their account ended", false)
	ended("active")

	team, owner := dash(f.prefix)+"-team", f.prefix+"_teamowner"
	f.exec(t, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	f.exec(t, `INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Edge')`, team, owner)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM tunnels WHERE owner_team_id=$1`, `UPDATE user_machines SET owner_team_id=NULL WHERE owner_team_id=$1`, `DELETE FROM billing_workspaces WHERE team_id=$1`, `DELETE FROM teams WHERE team_id=$1`} {
			_, _ = f.database.SQL().ExecContext(f.ctx, q, team)
		}
		_, _ = f.database.SQL().ExecContext(f.ctx, `UPDATE users SET status='active' WHERE id=$1`, f.account)
		_, _ = f.database.SQL().ExecContext(f.ctx, `DELETE FROM users WHERE id=$1`, owner)
	})
	f.exec(t, `INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	f.exec(t, `INSERT INTO billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',5,now()-interval '1 hour',now()+interval '1 hour')`, team)
	f.exec(t, `UPDATE user_machines SET owner_team_id=$2,configured_capabilities=ARRAY['terminal_host','tunnel_host'] WHERE id=$1`, f.machine, team)
	f.exec(t, `INSERT INTO team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, f.machine, f.account)
	f.exec(t, `INSERT INTO workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:x') ON CONFLICT DO NOTHING`, team)
	f.exec(t, `INSERT INTO workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,1,false,'all','','all_machines','','tunnel_manage',int4range(1,65535,'[]') FROM workspace_policies WHERE team_id=$1`, team)
	// A tunnel never changes hands; this one is made the team's as if it had been from the start,
	// so what the edge recorded for its Personal payer above goes too (an authority never changes its payer).
	tx, err := f.database.SQL().BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{`SET LOCAL session_replication_role=replica`,
		`UPDATE tunnels SET owner_team_id='` + team + `' WHERE id='` + tunnel + `'`,
		`UPDATE endpoints SET owner_team_id='` + team + `' WHERE tunnel_id='` + tunnel + `'`,
		`DELETE FROM usage_accounting_authorities WHERE route_id='route_` + f.prefix + `'`} {
		if _, err := tx.ExecContext(f.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	expect("the team's, the adder no longer in the team", true) // they are no member above
	for _, status := range []string{"suspended", "deleted"} {
		ended(status)
		expect("the team's, the adder "+status, true)
	}
}
