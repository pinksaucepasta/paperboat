package policy

import (
	"slices"
	"testing"
)

// machine_manage looks after a machine the team owns. It gives nothing on a member's own machine, owner and admins keep
// what they have, and "*" does not hold it.
func TestMachineManage(t *testing.T) {
	inv := team()
	inv.Members = append(inv.Members, Member{AccountID: "dee", Email: "dee@example.test", Role: "member"})
	c := mustCompile(t, `{"rules": [
		{"src": ["user:dee@example.test"], "dst": ["machine:*"], "allow": ["machine_manage"]},
		{"src": ["*"], "dst": ["machine:db1"], "deny": ["machine_manage"]},
		{"src": ["user:cy@example.test"], "dst": ["machine:*"], "allow": ["*"]}
	]}`, inv)
	for _, x := range []struct {
		account, machine string
		want             bool
		reason           string
	}{
		{"dee", "m-runner", true, "rule"},
		{"dee", "m-db1", false, "denied_by_rule"},
		{"dee", "m-web1", false, "not_team_owned"},
		{"cy", "m-runner", false, "no_rule"},
		{"cy", "m-web1", false, "not_team_owned"},
		{"bo", "m-db1", true, "admin"},
		{"ana", "m-db1", true, "admin"},
		{"bo", "m-web1", false, "not_team_owned"},
	} {
		if d := c.Decide(x.account, machine(x.machine), ActionMachineManage, 0); d.Allowed != x.want || d.Reason != x.reason {
			t.Errorf("%s on %s: %+v, want %v %s", x.account, x.machine, d, x.want, x.reason)
		}
	}
	for _, action := range MachineActions {
		if d := c.Decide("dee", machine("m-runner"), action, 0); d.Allowed {
			t.Errorf("machine_manage gives %s", action)
		}
	}
}

func TestMachineManageIsForTeamRulesOnly(t *testing.T) {
	for _, verb := range []string{"allow", "deny"} {
		_, _, errs := Validate([]byte(`{"rules": [{"src": ["*"], "dst": ["machine:*"], "`+verb+`": ["machine_manage"]}]}`), personal(), Limits{})
		if got := codes(errs); !slices.Equal(got, []string{"/rules/0/" + verb + "/0 team_only"}) {
			t.Errorf("%s in a personal workspace: %v", verb, got)
		}
	}
}
