package teams

import (
	"errors"
	"slices"
	"testing"
)

// Who can use a machine somebody adds now is what the rules say about it, not always nobody.
func TestWhoCanUseANewMachinePostgres(t *testing.T) {
	f := newPolicyFixture(t)
	ask := func(account string) NewMachineAccess {
		t.Helper()
		out, err := f.service.ExplainPolicy(f.ctx, account, f.team, PolicyExplainRequest{NewMachine: true})
		if err != nil || out.NewMachine == nil {
			t.Fatalf("%s: %+v %v", account, out, err)
		}
		return *out.NewMachine
	}
	member, other := "user:"+f.email(f.member), "user:"+f.email(f.other)
	for _, tc := range []struct {
		name, rules string
		people      int
		everyone    bool
		names       []string
		member      bool // the plain member may use one they add
	}{
		{"no rule", ``, 0, false, nil, false},
		{"a rule about another machine", `{"src": ["*"], "dst": ["machine:db1"], "allow": ["exec"]}`, 0, false, nil, false},
		{"every machine, everybody", `{"src": ["*"], "dst": ["machine:*"], "allow": ["exec"]}`, 4, true, []string{f.email(f.admin), f.email(f.member)}, true},
		{"every machine, one person", `{"src": ["` + member + `"], "dst": ["machine:*"], "allow": ["files"]}`, 1, false, []string{f.email(f.member)}, true},
		{"denied again", `{"src": ["*"], "dst": ["machine:*"], "allow": ["exec"]}, {"src": ["` + member + `"], "dst": ["machine:*"], "deny": ["*"]}`, 3, false, []string{f.email(f.admin), f.email(f.owner)}, false},
		{"what the owner adds", `{"src": ["` + other + `"], "dst": ["added-by:user:` + f.email(f.owner) + `"], "allow": ["terminal"]}`, 1, false, []string{f.email(f.other)}, false},
		{"private access is off", `{"src": ["*"], "dst": ["machine:*"], "allow": ["private_access"]}`, 0, false, nil, false},
	} {
		f.save(`{"rules": [` + tc.rules + `]}`)
		got := ask(f.owner)
		if got.People == nil || *got.People != tc.people || got.Everyone != tc.everyone || !slices.Equal(got.Names, tc.names) {
			t.Errorf("%s: %+v (people %v)", tc.name, got, got.People)
		}
		// A member who may not read the policy is told about themselves only.
		if got := ask(f.member); got.You != tc.member || got.People != nil || got.Everyone || got.Names != nil {
			t.Errorf("%s, asked by a member: %+v", tc.name, got)
		}
	}
	own, err := f.service.ExplainPolicy(f.ctx, f.member, "personal", PolicyExplainRequest{NewMachine: true})
	if err != nil || own.NewMachine == nil || !own.NewMachine.You || *own.NewMachine.People != 1 {
		t.Errorf("the owner of a personal workspace: %+v %v", own.NewMachine, err)
	}
	var invalid *PolicyInvalidError
	if _, err := f.service.ExplainPolicy(f.ctx, f.owner, f.team, PolicyExplainRequest{NewMachine: true, Src: member}); !errors.As(err, &invalid) {
		t.Errorf("mixed with another question: %v", err)
	}
	f.save(`{"rules": [{"src": ["*"], "dst": ["machine:*"], "allow": ["exec"]}]}`)
	f.exec(`UPDATE paperboat.billing_workspaces SET period_start=now()-interval '2 hours',period_end=now()-interval '1 hour' WHERE team_id=$1`, f.team)
	if got := ask(f.owner); got.People == nil || *got.People != 0 || got.You {
		t.Errorf("a team whose plan ended: %+v", got)
	}
}
