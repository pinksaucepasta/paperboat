package teams

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// Who has access is what the policy decides, by hand or by rule, and one change for several people is all or nothing.
func TestMachineAccessOnPostgres(t *testing.T) {
	f := newPolicyFixture(t)
	f.save(fmt.Sprintf(`{"groups": {"group:ops": ["user:%s"]}, "tags": {"tag:prod": ["machine:db1"]}, "rules": [
  {"src": ["role:member"], "dst": ["machine:db1"], "allow": ["exec"]},
  {"src": ["*"], "dst": ["tag:prod"], "allow": ["terminal"]},
  {"src": ["group:ops"], "dst": ["machine:*"], "allow": ["files"]},
  {"src": ["group:ops"], "dst": ["machine:runner"], "deny": ["files"]}]}`, f.email(f.other)))
	// Members like each other are counted, not read.
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT $1||g,$1||g,$1||g||'@example.test','active' FROM generate_series(1,30) g`, f.team+"-x")
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) SELECT $1,$1||'-x'||g,1,'member',true FROM generate_series(1,30) g`, f.team)
	t.Cleanup(func() {
		f.exec(`DELETE FROM paperboat.team_members WHERE team_id=$1 AND starts_with(account_id,$1||'-x')`, f.team)
		f.exec(`DELETE FROM paperboat.users WHERE starts_with(id,$1||'-x')`, f.team)
	})
	access := func() map[string]MachineAccess {
		t.Helper()
		out, cursor := map[string]MachineAccess{}, ""
		for {
			page, err := f.service.MachineAccessList(f.ctx, f.owner, f.team, cursor, 3)
			if err != nil || *page.Total != 4 {
				t.Fatalf("%d machines, %v", page.Total, err)
			}
			for _, row := range page.Items {
				out[row.MachineID] = row
			}
			if cursor = page.NextCursor; cursor == "" {
				return out
			}
		}
	}
	want := func(when, machine string, people int, team ...string) {
		t.Helper()
		got := access()[machine]
		slices.Sort(got.Team)
		if got.People != people || !slices.Equal(got.Team, team) {
			t.Errorf("%s: %+v, want the team to have %v and %d people more", when, got, team, people)
		}
	}
	want("by hand and by tag", f.db1, 1, "exec", "terminal")
	want("a group's rule", f.web1, 1)
	want("a deny", f.runner, 0)

	detail := func(actor string, accounts ...string) (MachineAccessDetail, error) {
		return f.service.MachineAccess(f.ctx, actor, f.team, f.db1, accounts)
	}
	got, err := detail(f.owner, f.other, f.member)
	if err != nil || !reflect.DeepEqual(got.Items, []MachineAccessEntry{
		{Granted: []string{"exec"}, Policy: []string{"terminal"}, Blocked: []string{}},
		{AccountID: f.other, Granted: []string{}, Policy: []string{"terminal", "files"}, Blocked: []string{}},
		{AccountID: f.member, Granted: []string{}, Policy: []string{"terminal"}, Blocked: []string{}}}) {
		t.Fatalf("detail %+v %v", got, err)
	}

	op, last := 0, MachineAccessChange{}
	change := func(actor string, r MachineAccessChange) error {
		t.Helper()
		op++
		current, err := f.service.Get(f.ctx, f.owner, f.team)
		if err != nil {
			t.Fatal(err)
		}
		r.OperationID, r.ExpectedGeneration = fmt.Sprint(f.team, op), current.Generation
		if r.MachineID == "" {
			r.MachineID = f.db1
		}
		last = r
		_, err = f.service.ChangeMachineAccess(f.ctx, actor, f.team, r)
		return err
	}
	if err := change(f.owner, MachineAccessChange{AccountIDs: []string{f.member}, Add: []string{"managed_ssh"}}); err != nil {
		t.Fatal(err)
	}
	// Two people with different access: only what is named changes for each.
	if err := change(f.owner, MachineAccessChange{AccountIDs: []string{f.member, f.other}, Everyone: true, Add: []string{"files"}, Remove: []string{"exec"}}); err != nil {
		t.Fatal(err)
	}
	got, err = detail(f.owner, f.member, f.other)
	granted := [][]string{}
	for _, item := range got.Items {
		granted = append(granted, item.Granted)
	}
	if err != nil || !reflect.DeepEqual(granted, [][]string{{"files"}, {"files", "managed_ssh"}, {}}) { // who has files through a group keeps it that way only
		t.Fatalf("granted %v %v", granted, err)
	}
	if f.sqlAllowed(f.admin, f.db1, "exec", 0) || !f.sqlAllowed(f.member, f.db1, "managed_ssh", 0) || !f.sqlAllowed(f.member, f.db1, "files", 0) {
		t.Error("the change is not what is enforced")
	}
	// Somebody who is no member: nothing changes for the others either.
	if err := change(f.owner, MachineAccessChange{AccountIDs: []string{f.other, "nobody"}, Add: []string{"exec"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a stranger among the people: %v", err)
	}
	if again, err := detail(f.owner, f.member, f.other); err != nil || !reflect.DeepEqual(again, got) {
		t.Fatalf("a refused change changed %+v %v", again, err)
	}

	// Only who manages the machine's access asks and changes: owners and admins, and the owner of a shared machine.
	if _, err := detail(f.member); !errors.Is(err, ErrForbidden) {
		t.Errorf("a member reads another machine's access: %v", err)
	}
	if err := change(f.member, MachineAccessChange{Everyone: true, Add: []string{"exec"}}); !errors.Is(err, ErrForbidden) {
		t.Errorf("a member changes another machine's access: %v", err)
	}
	if err := change(f.member, MachineAccessChange{MachineID: f.web1, Everyone: true, Add: []string{"exec"}}); err != nil {
		t.Errorf("the owner of a shared machine: %v", err)
	}
	if page, err := f.service.MachineAccessList(f.ctx, f.member, f.team, "", 0); err != nil || *page.Total != 1 || page.Items[0].MachineID != f.web1 || !slices.Equal(page.Items[0].Team, []string{"exec"}) {
		t.Errorf("a member's own machines: %+v %v", page, err)
	}
	// A repeated request of that owner, no admin, answers as the first did.
	if _, err := f.service.ChangeMachineAccess(f.ctx, f.member, f.team, last); err != nil {
		t.Errorf("a repeated change by the owner of a shared machine: %v", err)
	}
	// The owner's Personal policy denies them: the team's rule does not give it to them, and the dialog says it is blocked.
	f.exec(`INSERT INTO paperboat.workspace_policies(owner_account,source,digest,version) VALUES($1,'{}','',1) ON CONFLICT DO NOTHING`, f.member)
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
	 SELECT id,0,true,'account',$1,'machine',$2,'exec',int4range(1,65536) FROM paperboat.workspace_policies WHERE owner_account=$1`, f.member, f.web1)
	if row := access()[f.web1]; f.sqlAllowed(f.member, f.web1, "exec", 0) || slices.Contains(row.Team, "exec") {
		t.Errorf("the owner's own deny: listed as %+v", row)
	}
	if own, err := f.service.MachineAccess(f.ctx, f.owner, f.team, f.web1, []string{f.member, f.other}); err != nil || !slices.Equal(own.Items[1].Blocked, []string{"exec"}) || len(own.Items[0].Blocked)+len(own.Items[2].Blocked) != 0 {
		t.Errorf("blocked for its owner only: %+v %v", own, err)
	}
	// A Personal deny on some ports: one line for whom it holds, and nothing is blocked as a whole.
	for i, deny := range [][2]string{{"all", "[22,23)"}, {"all", "[8000,8101)"}, {"account", "[5432,5433)"}} {
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
		 SELECT id,$2,true,$3,CASE $3 WHEN 'all' THEN '' ELSE $1 END,'machine',$4,'private_access',$5::int4range FROM paperboat.workspace_policies WHERE owner_account=$1`, f.member, i+1, deny[0], f.web1, deny[1])
	}
	own, err := f.service.MachineAccess(f.ctx, f.owner, f.team, f.web1, []string{f.member, f.other})
	if err != nil || own.Items[0].BlockedPorts != "22,8000-8100" || own.Items[1].BlockedPorts != "22,5432,8000-8100" || own.Items[2].BlockedPorts != "22,8000-8100" || slices.Contains(own.Items[1].Blocked, "private_access") {
		t.Errorf("blocked ports: %+v %v", own, err)
	}
	// The team's policy denies some ports, to everybody on every machine and to one person on one: a line of its own.
	for i, deny := range [][5]string{{"role", "member", "all_machines", "", "[25,26)"}, {"account", f.other, "machine", f.web1, "[3306,3308)"}} {
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
		 SELECT id,$2,true,$3,$4,$5,$6,'private_access',$7::int4range FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, 100+i, deny[0], deny[1], deny[2], deny[3], deny[4])
	}
	own, err = f.service.MachineAccess(f.ctx, f.owner, f.team, f.web1, []string{f.member, f.other})
	if err != nil || own.Items[0].TeamBlockedPorts != "25" || own.Items[1].TeamBlockedPorts != "25" || own.Items[2].TeamBlockedPorts != "25,3306-3307" || own.Items[0].BlockedPorts != "22,8000-8100" {
		t.Errorf("ports the team blocks: %+v %v", own, err)
	}
	if teams, err := f.service.MachineAccess(f.ctx, f.owner, f.team, f.db1, nil); err != nil || teams.Items[0].TeamBlockedPorts != "25" || teams.Items[0].BlockedPorts != "" {
		t.Errorf("ports blocked on the team's own machine: %+v %v", teams, err)
	}
	for name, r := range map[string]MachineAccessChange{"nobody named": {MachineID: f.db1, Add: []string{"exec"}}, "nothing named": {MachineID: f.db1, Everyone: true},
		"given and taken": {MachineID: f.db1, Everyone: true, Add: []string{"exec"}, Remove: []string{"exec"}}, "no such action": {MachineID: f.db1, Everyone: true, Add: []string{"exit_node"}},
		"too many people": {MachineID: f.db1, AccountIDs: strings.Split(strings.Repeat("a,", 100)+"a", ","), Add: []string{"exec"}}} {
		if _, err := f.service.ChangeMachineAccess(f.ctx, f.owner, f.team, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
