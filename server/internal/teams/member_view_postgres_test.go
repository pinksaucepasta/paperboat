package teams

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/policy"
)

// A plain member (no right to manage access, no machine shared) gets no rules, no draft testing and no name of a machine
// or service they cannot reach, and neither does one who shared a machine; owners, admins and auditors read the policy.
func TestPlainMemberSeesOnlyWhatTheyReach(t *testing.T) {
	f := newPolicyFixture(t)
	plain, auditor := "pp_"+f.team[4:], "pu_"+f.team[4:]
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, []string{plain, auditor})
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true),($1,$3,1,'auditor',true)`, f.team, plain, auditor)
	t.Cleanup(func() {
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.api_tokens WHERE account_id=$1`, plain)
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.team_members WHERE account_id=ANY($1)`, []string{plain, auditor})
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.users WHERE id=ANY($1)`, []string{plain, auditor})
	})
	self := "user:" + f.email(plain)
	f.save(`{"tags": {"tag:open": ["machine:db1", "machine:runner"], "tag:closed": ["machine:runner"]}, "rules": [
	 {"src": ["` + self + `"], "dst": ["machine:db1"], "allow": ["exec"]},
	 {"src": ["user:` + f.email(f.other) + `"], "dst": ["machine:runner"], "allow": ["exec"]}]}`)

	var invalid *PolicyInvalidError
	for _, who := range []struct {
		account string
		want    error
	}{{f.owner, nil}, {f.admin, nil}, {f.member, ErrPolicyReadForbidden}, {auditor, nil}, {plain, ErrPolicyReadForbidden}} {
		if _, err := f.service.Policy(f.ctx, who.account, f.team, 0); !errors.Is(err, who.want) {
			t.Errorf("policy for %s: %v", who.account, err)
		}
		if _, err := f.service.Policy(f.ctx, who.account, f.team, 1); !errors.Is(err, who.want) {
			t.Errorf("old version for %s: %v", who.account, err)
		}
		if _, err := f.service.PolicyVersions(f.ctx, who.account, f.team, 0, ""); !errors.Is(err, who.want) {
			t.Errorf("versions for %s: %v", who.account, err)
		}
		if _, err := f.service.ValidatePolicy(f.ctx, who.account, f.team, []byte(`{"rules": []}`)); !errors.Is(err, who.want) {
			t.Errorf("validate for %s: %v", who.account, err)
		}
	}

	explain := func(r PolicyExplainRequest) (PolicyExplanation, error) {
		return f.service.ExplainPolicy(f.ctx, plain, f.team, r)
	}
	draft := `{"rules": []}`
	if _, err := explain(PolicyExplainRequest{Policy: &draft, Src: self}); !errors.Is(err, ErrPolicyReadForbidden) {
		t.Errorf("draft: %v", err)
	}
	for _, r := range []PolicyExplainRequest{{Dst: "machine:db1", Action: "exec"}, {Src: "user:" + f.email(f.other)}, {Src: "user:nobody@example.test"},
		{Src: "user:" + f.email(f.other), APIToken: "ci"}} {
		if _, err := explain(r); !errors.Is(err, ErrPolicyExplainForbidden) {
			t.Errorf("explain %+v: %v", r, err)
		}
	}
	own, err := explain(PolicyExplainRequest{Src: self, Dst: "machine:db1", Action: "exec"})
	if err != nil || !own.Decision.Allowed || own.Decision.Rules != nil {
		t.Errorf("own access: %+v %v", own.Decision, err)
	}
	if plainly, err := explain(PolicyExplainRequest{Src: f.email(plain), Dst: "machine:db1", Action: "exec"}); err != nil || !plainly.Decision.Allowed {
		t.Errorf("own access by the address alone: %+v %v", plainly.Decision, err)
	}
	if _, err := explain(PolicyExplainRequest{Src: f.email(f.other)}); !errors.Is(err, ErrPolicyExplainForbidden) {
		t.Errorf("somebody else by the address alone: %v", err)
	}
	can, err := explain(PolicyExplainRequest{})
	if err != nil || len(can.WhatCan) != 1 || can.WhatCan[0].Target != "machine:db1" || can.WhatCan[0].Rules != nil {
		t.Errorf("what they can: %+v %v", can.WhatCan, err)
	}
	refusal := func(name string) string {
		_, err := explain(PolicyExplainRequest{Src: self, Dst: name, Action: "exec"})
		if !errors.As(err, &invalid) {
			t.Fatalf("%s: %v", name, err)
		}
		return strings.ReplaceAll(invalid.Errors[0].Code+invalid.Errors[0].Message, name, "X")
	}
	if a, b := refusal("machine:runner"), refusal("machine:absent"); a != b {
		t.Errorf("an unreachable machine answers %q, an absent one %q", a, b)
	}

	tags, err := f.service.WorkspaceTagList(f.ctx, plain, f.team)
	if err != nil || len(tags.Tags) != 1 || tags.Tags[0].Name != "tag:open" || !slices.Equal(tags.Tags[0].Machines, []string{f.db1}) {
		t.Errorf("tags: %+v %v", tags, err)
	}
	if all, err := f.service.WorkspaceTagList(f.ctx, f.owner, f.team); err != nil || len(all.Tags) != 2 {
		t.Errorf("the owner's tags: %+v %v", all, err)
	}
	machines, err := f.service.Machines(f.ctx, plain, f.team, "", 0)
	if err != nil || machines.Count() != 1 || len(machines.Items) != 1 || machines.Items[0].MachineID != f.db1 {
		t.Errorf("team machines: %+v %v", machines, err)
	}
	if all, err := f.service.Machines(f.ctx, auditor, f.team, "", 0); err != nil || all.Count() != 4 {
		t.Errorf("the auditor's team machines: %+v %v", all, err)
	}
	team, err := f.service.Get(f.ctx, plain, f.team)
	if err != nil {
		t.Fatal(err)
	}
	view := ViewFor(team, plain)
	if raw, _ := json.Marshal(view); strings.Contains(string(raw), f.runner) {
		t.Errorf("the team names a machine they cannot reach: %s", raw)
	}
	if view.MachineCount != machines.Count() || view.GrantCount != 0 || view.MemberCount != 6 {
		t.Errorf("counts %d machines, %d grants, %d members", view.MachineCount, view.GrantCount, view.MemberCount)
	}
	if team, err = f.service.Get(f.ctx, auditor, f.team); err != nil || len(ViewFor(team, auditor).MachineGrants) != 2 {
		t.Errorf("the auditor's team: %+v %v", team.MachineGrants, err)
	} else if view := ViewFor(team, auditor); view.MachineCount != 4 {
		t.Errorf("the auditor's machine count %d", view.MachineCount)
	}

	// Creating an API token is no way to ask which names exist.
	scope := func(account, dst string) string {
		var errs policy.Errors
		if err := f.store.InTx(f.ctx, func(ctx context.Context, tx *db.Tx) (err error) {
			_, errs, err = TokenScopeRowsTx(ctx, tx, Workspace{TeamID: f.team}, account, []policy.ScopeEntry{{Dst: []string{dst}, Allow: []string{"exec"}}})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(errs) == 0 {
			return ""
		}
		return strings.ReplaceAll(errs.Error(), strings.TrimPrefix(dst, "machine:"), "X")
	}
	if a, b := scope(plain, "machine:runner"), scope(plain, "machine:absent"); a != b || a == "" {
		t.Errorf("a token scope answers %q for an unreachable machine, %q for an absent one", a, b)
	}
	if a, b := scope(plain, "tag:open"), scope(f.owner, "machine:runner"); a != "" || b != "" {
		t.Errorf("scopes refused: %q %q", a, b)
	}
}

// Sharing a machine is no way to read the workspace's rules: the sharer sees and changes who may use that machine, and
// everything else as any member.
func TestSharerManagesOnlyTheirMachine(t *testing.T) {
	f := newPolicyFixture(t)
	web, other := "machine:"+f.email(f.member)+"/web1", "user:"+f.email(f.other)
	f.save(`{"tags": {"tag:secret": ["machine:runner"], "tag:web": ["` + web + `"]}, "rules": [
	 {"src": ["` + other + `"], "dst": ["machine:runner"], "allow": ["exec"]},
	 {"src": ["` + other + `"], "dst": ["tag:web"], "allow": ["files"]},
	 {"src": ["` + other + `"], "dst": ["` + web + `"], "allow": ["exec"]}],
	 "tests": [{"src": "` + other + `", "dst": "` + web + `", "allow": ["files"]}, {"src": "` + other + `", "dst": "machine:runner", "deny": ["terminal"]}]}`)

	if _, err := f.service.Policy(f.ctx, f.member, f.team, 0); !errors.Is(err, ErrPolicyReadForbidden) {
		t.Errorf("policy: %v", err)
	}
	if _, err := f.service.SavePolicy(f.ctx, f.member, f.team, PolicySaveRequest{Policy: `{"rules": []}`}); !errors.Is(err, ErrPolicyForbidden) {
		t.Errorf("save: %v", err)
	}
	if _, err := f.service.RestorePolicy(f.ctx, f.member, f.team, PolicyRestoreRequest{Version: 1}); !errors.Is(err, ErrPolicyForbidden) {
		t.Errorf("restore: %v", err)
	}

	team, err := f.service.Get(f.ctx, f.member, f.team)
	if err != nil {
		t.Fatal(err)
	}
	view := ViewFor(team, f.member)
	if len(view.MachineGrants) != 1 || view.MachineGrants[0].MachineID != f.web1 || view.MachineGrants[0].AccountID != f.other || view.MachineCount != 1 {
		t.Errorf("team: %+v, %d machines", view.MachineGrants, view.MachineCount)
	}
	if page, err := f.service.Machines(f.ctx, f.member, f.team, "", 0); err != nil || page.Count() != 1 || page.Items[0].MachineID != f.web1 {
		t.Errorf("machines: %+v %v", page, err)
	}
	tags, err := f.service.WorkspaceTagList(f.ctx, f.member, f.team)
	if err != nil || tags.CanEdit != "own_machines" || len(tags.Tags) != 1 || tags.Tags[0].Name != "tag:web" {
		t.Errorf("tags: %+v %v", tags, err)
	}
	who, err := f.service.ExplainPolicy(f.ctx, f.member, f.team, PolicyExplainRequest{Dst: web, Action: "files"})
	if err != nil || len(who.WhoCan) == 0 {
		t.Fatalf("who can use their machine: %+v %v", who, err)
	}
	for _, a := range who.WhoCan {
		if a.Rules != nil || a.Target != web {
			t.Errorf("who can: %+v", a)
		}
	}
	for _, name := range []string{"machine:runner", "machine:absent"} {
		if _, err := f.service.ExplainPolicy(f.ctx, f.member, f.team, PolicyExplainRequest{Dst: name, Action: "exec"}); !errors.Is(err, ErrPolicyExplainForbidden) {
			t.Errorf("who can use %s: %v", name, err)
		}
	}

	// The per-machine calls change it; a refusal by the file's own tests names nobody.
	if _, err := f.service.SetMachineTags(f.ctx, f.member, f.team, f.runner, MachineTagsRequest{ExpectedVersion: tags.PolicyVersion}); !errors.Is(err, ErrPolicyForbidden) {
		t.Errorf("another's machine tagged: %v", err)
	}
	var invalid *PolicyInvalidError
	if _, err := f.service.SetMachineTags(f.ctx, f.member, f.team, f.web1, MachineTagsRequest{ExpectedVersion: tags.PolicyVersion}); !errors.As(err, &invalid) || strings.Contains(invalid.Errors.Error(), "@") || strings.Contains(invalid.Errors.Error(), "runner") {
		t.Errorf("a change the tests refuse: %v", err)
	}
	if _, err := f.service.GrantMachine(f.ctx, f.member, f.team, MachineGrantRequest{OperationID: "op_" + f.team, ExpectedGeneration: view.Generation, MachineID: f.web1, Audience: "selected_member", AccountID: f.other, Capabilities: []string{"terminal"}, Active: true}); err != nil || !f.sqlAllowed(f.other, f.web1, "terminal", 0) {
		t.Errorf("per-machine access: %v", err)
	}
}

// Per-machine access the policy's own tests refuse: one who reads the policy is told the failing test, a member who shared
// the machine only that the policy refuses, and nothing is saved.
func TestMachineGrantRefusedByPolicyTests(t *testing.T) {
	f := newPolicyFixture(t)
	target, subject := "machine:"+f.email(f.member)+"/web1", "user:"+f.email(f.other)
	saved := f.save(`{"rules": [], "tests": [{"src": "` + subject + `", "dst": "` + target + `", "deny": ["terminal"]}]}`)
	for _, who := range []struct {
		account string
		named   bool
	}{{f.admin, true}, {f.member, false}} {
		team, err := f.service.Get(f.ctx, who.account, f.team)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.service.GrantMachine(f.ctx, who.account, f.team, MachineGrantRequest{OperationID: "op_" + who.account, ExpectedGeneration: team.Generation, MachineID: f.web1, Audience: "selected_member", AccountID: f.other, Capabilities: []string{"terminal"}, Active: true})
		var invalid *PolicyInvalidError
		if !errors.As(err, &invalid) || len(invalid.Errors) != 1 {
			t.Fatalf("%s: %v", who.account, err)
		}
		if got := invalid.Errors[0]; who.named != (got.Path == "/tests/0/deny/0") || who.named != strings.Contains(got.Message, subject) {
			t.Errorf("%s was told %+v", who.account, got)
		}
	}
	if now, err := f.service.Policy(f.ctx, f.owner, f.team, 0); err != nil || now.Version != saved.Version || f.sqlAllowed(f.other, f.web1, "terminal", 0) {
		t.Errorf("a refused grant was saved: %v %v", now.Version, err)
	}
}

func TestGrantPageShowsAMemberTheirOwn(t *testing.T) {
	f := newPolicyFixture(t)
	plain := "pg_" + f.team[4:]
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, plain)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, f.team, plain)
	t.Cleanup(func() {
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.team_members WHERE account_id=$1`, plain)
		_, _ = f.store.SQL().Exec(`DELETE FROM paperboat.users WHERE id=$1`, plain)
	})
	f.save(`{"rules": [{"src": ["user:` + f.email(plain) + `"], "dst": ["env:team"], "allow": ["env_read"]}, {"src": ["user:` + f.email(f.other) + `"], "dst": ["env:team"], "allow": ["env_read"]}]}`)
	page, err := f.service.Grants(f.ctx, plain, f.team, "", 0)
	if err != nil || page.Count() != 1 || len(page.Items) != 1 || page.Items[0].AccountID != plain {
		t.Errorf("a member's grants: %+v %v", page, err)
	}
	if page, err = f.service.Grants(f.ctx, f.owner, f.team, "", 0); err != nil || page.Count() != 2 {
		t.Errorf("the owner's grants: %+v %v", page, err)
	}
}
