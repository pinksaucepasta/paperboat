package teams

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// Explain says what the server does for a team whose plan ended: the owner and admins still look after its machines
// (machine_management_allowed asks no plan), a rule's machine_manage does not work, and a suspended team stops both.
func TestExplainLookingAfterAMachineOfAnUnpaidTeamPostgres(t *testing.T) {
	f := newPolicyFixture(t)
	f.save(`{"rules": [{"src": ["user:` + f.email(f.member) + `"], "dst": ["machine:db1"], "allow": ["machine_manage"]}]}`)
	check := func(account, guardrail string) {
		t.Helper()
		got, err := f.service.ExplainPolicy(f.ctx, f.owner, f.team, PolicyExplainRequest{Src: "user:" + f.email(account), Dst: "machine:db1", Action: policy.ActionMachineManage})
		if err != nil || got.Decision == nil {
			t.Fatalf("%s: %+v %v", account, got, err)
		}
		var allowed bool
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.machine_upkeep_allowed($1,$2)`, account, f.db1).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		if got.Decision.Allowed != allowed || allowed != (guardrail == "") || got.Decision.Guardrail != guardrail {
			t.Errorf("%s: explain says %+v, the server allows %v, want guardrail %q", account, *got.Decision, allowed, guardrail)
		}
	}
	for _, account := range []string{f.owner, f.admin, f.member} {
		check(account, "")
	}
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '2 hours',period_end=now()-interval '1 hour' WHERE team_id=$1`, f.team)
	check(f.owner, "")
	check(f.admin, "")
	check(f.member, "team_not_entitled")
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	check(f.admin, "team_suspended")
	check(f.member, "team_suspended")
}
