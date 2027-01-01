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

// Renaming takes nobody's access over: the stored file holds IDs, so when two machines or two services swap names, each rule
// follows what it was for, also after the next save. A service published anew under a freed name starts with none.
func TestSwappedNamesKeepTheirRules(t *testing.T) {
	inv := team()
	inv.Services = append(inv.Services, Service{ID: "sv-db", Name: "db", MachineID: "m-runner", Kind: "port", Port: 5432, Publisher: "ana"})
	stored, err := Internalize([]byte(`{"rules": [
		{"src": ["user:cy@example.test"], "dst": ["machine:runner"], "allow": ["terminal"]},
		{"src": ["user:cy@example.test"], "dst": ["service:runner/db"], "allow": ["private_access"]}
	]}`), inv)
	if err != nil {
		t.Fatal(err)
	}
	saved := func(inv Inventory) Compiled {
		t.Helper()
		file, err := Externalize(stored, inv)
		if err != nil {
			t.Fatal(err)
		}
		return mustCompile(t, string(file), inv)
	}
	may := func(c Compiled, target Target, action string) bool {
		return len(c.matching(c.Allows, "cy", target, action)) > 0
	}
	swapped := inv
	swapped.Machines = slices.Clone(inv.Machines)
	swapped.Machines[0].Alias, swapped.Machines[1].Alias = "runner", "db1"
	swapped.Services = slices.Clone(inv.Services)
	last := len(swapped.Services) - 1
	swapped.Services[2].Name, swapped.Services[last].Name = "db", "app"
	c := saved(swapped)
	if !may(c, machine("m-runner"), ActionTerminal) || may(c, machine("m-db1"), ActionTerminal) {
		t.Error("the rule went to the machine that took the name")
	}
	if !may(c, service("sv-db"), ActionPrivateAccess) || may(c, service("sv-app"), ActionPrivateAccess) {
		t.Error("the rule went to the service that took the name")
	}
	anew := inv
	anew.Services = slices.Clone(inv.Services)
	anew.Services[last].ID, anew.Services[last].Port = "sv-new", 22
	if may(saved(anew), service("sv-new"), ActionPrivateAccess) {
		t.Error("a new service has the access of the one that had its name")
	}
}
