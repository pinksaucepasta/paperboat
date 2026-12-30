package teams

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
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

// A machine the team owns stays covered by who added it after they leave, by name and through a group; the policy can still be
// saved, and joining again gives nothing back.
func TestAddedByHoldsAfterTheyLeftOnPostgres(t *testing.T) {
	f := newPolicyFixture(t)
	view := f.save(fmt.Sprintf(`{"groups": {"group:platform": ["user:%[1]s"]}, "rules": [
  {"src": ["role:member"], "dst": ["machine:*"], "allow": ["files", "terminal"]},
  {"src": ["group:platform"], "dst": ["machine:db1"], "allow": ["exec"]},
  {"src": ["*"], "dst": ["added-by:group:platform"], "deny": ["files"]},
  {"src": ["*"], "dst": ["added-by:user:%[1]s"], "deny": ["terminal"]},
  {"src": ["role:member"], "dst": ["added-by:group:platform"], "allow": ["managed_ssh"]}]}`, f.email(f.admin)))
	check := func(when string) {
		t.Helper()
		for capability, want := range map[string]bool{"files": false, "terminal": false, "managed_ssh": true} {
			if got := f.sqlAllowed(f.other, f.runner, capability, 0); got != want {
				t.Errorf("%s: %s on what they added: %v, want %v", when, capability, got, want)
			}
		}
		if !f.sqlAllowed(f.other, f.db1, "files", 0) || f.sqlAllowed(f.admin, f.db1, "exec", 0) != (when == "saved") {
			t.Errorf("%s: another machine follows them", when)
		}
	}
	check("saved")
	if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := Lock(ctx, tx); err != nil {
			return err
		}
		return RemoveMemberTx(ctx, tx, f.team, f.admin)
	}); err != nil {
		t.Fatal(err)
	}
	check("left")
	before := view.Version
	view, err := f.service.Policy(f.ctx, f.owner, f.team, 0)
	if err != nil || view.Version == before || strings.Contains(view.Policy, `"user:`+f.email(f.admin)) || !strings.Contains(view.Policy, `"added-by:user:`+f.email(f.admin)) {
		t.Fatalf("after they left: %v\n%s", err, view.Policy)
	}
	if again := f.save(strings.Replace(view.Policy, `"rules"`, `"hold_files": "own", "rules"`, 1)); again.Version == view.Version {
		t.Error("the file as it reads could not be saved")
	}
	check("saved again")
	f.exec(`UPDATE paperboat.team_members SET active=true WHERE team_id=$1 AND account_id=$2`, f.team, f.admin)
	check("back")
}
