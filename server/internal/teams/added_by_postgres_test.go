package teams

import (
	"fmt"
	"testing"
)

// A rule on every machine, or on the machines a group added, gives access with nothing granted by hand, from the moment a
// machine is in the team, and follows the group.
func TestRulesReachAMachineFromTheMomentItJoinsOnPostgres(t *testing.T) {
	f := newPolicyFixture(t)
	policy := func(group string) string {
		return fmt.Sprintf(`{"groups": {"group:platform": ["user:%s"], "group:ops": ["user:%s"]}, "rules": [
  {"src": ["group:ops"], "dst": ["machine:*"], "allow": ["exec"]},
  {"src": ["role:member"], "dst": ["added-by:group:platform"], "allow": ["terminal"]},
  {"src": ["*"], "dst": ["added-by:user:%s"], "deny": ["files"]},
  {"src": ["role:member"], "dst": ["machine:*"], "allow": ["files"]}]}`, f.email(group), f.email(f.other), f.email(f.other))
	}
	check := func(when, machine, capability string, want bool) {
		t.Helper()
		if got := f.sqlAllowed(f.other, machine, capability, 0); got != want {
			t.Errorf("%s: %s on %s: %v, want %v", when, capability, machine, got, want)
		}
	}
	f.save(policy(f.member))
	check("saved", f.web1, "exec", true)
	check("saved", f.web1, "terminal", true)
	check("saved", f.runner, "terminal", false)
	check("saved", f.db1, "files", true)
	check("a deny on who added it", f.web1b, "files", false)

	late := f.web1 + "-late"
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online) VALUES($1,$2,$1,'late','linux','amd64','/w','online','occupied',true)`, late, f.member)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, late)
		f.exec(`DELETE FROM paperboat.user_machines WHERE id=$1`, late)
	})
	check("not in the team", late, "exec", false)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, f.team, late, f.member)
	check("joined", late, "exec", true)
	check("joined", late, "terminal", true)
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE resource_id=$1`, late)
	check("left", late, "terminal", false)
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE resource_id=$1`, late)
	check("back", late, "terminal", true)

	f.save(policy(f.admin)) // the group changes
	check("group changed", late, "terminal", false)
	check("group changed", f.runner, "terminal", true)
}
