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
	want("a group's rule, and its owner's tunnels", f.web1, 2)
	want("a deny", f.runner, 0)

	detail := func(actor string, accounts ...string) (MachineAccessDetail, error) {
		return f.service.MachineAccess(f.ctx, actor, f.team, f.db1, accounts)
	}
	got, err := detail(f.owner, f.other, f.member)
	if err != nil || !reflect.DeepEqual(got.Items, []MachineAccessEntry{
		{Granted: []string{"exec"}, Policy: []string{"terminal"}, Blocked: []string{}, Always: []string{}},
		{AccountID: f.other, Granted: []string{}, Policy: []string{"terminal", "files"}, Blocked: []string{}, Always: []string{}},
		{AccountID: f.member, Granted: []string{}, Policy: []string{"terminal"}, Blocked: []string{}, Always: []string{}}}) {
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
	// Tunnels are the owner's on their machine whatever the team says, until their own policy turns them off: as enforced.
	f.save(`{"rules": [{"src": ["*"], "dst": ["machine:*"], "deny": ["tunnel_manage"]}]}`)
	for _, off := range []bool{false, true} {
		if off {
			f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
			 SELECT id,1,true,'account',$1,'machine',$2,'tunnel_manage',int4range(1,65536) FROM paperboat.workspace_policies WHERE owner_account=$1`, f.member, f.web1)
		}
		got, err := f.service.MachineAccess(f.ctx, f.owner, f.team, f.web1, []string{f.member, f.other})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range got.Items[1:] {
			var enforced bool
			if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.workspace_publisher_host_capability_allowed($1,$2,$3,'tunnel_manage')`, item.AccountID, f.team, f.web1).Scan(&enforced); err != nil {
				t.Fatal(err)
			}
			always, blocked := slices.Contains(item.Always, "tunnel_manage"), slices.Contains(item.Blocked, "tunnel_manage")
			if always != enforced || blocked == always || always != (item.AccountID == f.member && !off) {
				t.Errorf("tunnels, off by the owner %v: %+v, enforced %v", off, item, enforced)
			}
		}
		if row := access()[f.web1]; row.People != map[bool]int{false: 1, true: 0}[off] {
			t.Errorf("tunnels only, off by the owner %v: %d people", off, row.People)
		}
	}
	// Private access is blocked when no port that ticking it opens would open, and given when every one is open already.
	member := "user:" + f.email(f.member)
	for _, c := range []struct {
		name, rules     string
		blocked, policy bool // private_access, for member
		everybody       bool // blocked for them too
	}{
		{name: "a deny without ports, and no allow", rules: `{"src": ["` + member + `"], "dst": ["machine:db1"], "deny": ["private_access"]}`, blocked: true},
		{name: "a deny of exactly the default ports", rules: `{"src": ["` + member + `"], "dst": ["machine:db1"], "deny": ["private_access"], "ports": [80, 443, "1024-65535"]}`, blocked: true},
		{name: "a deny of one port", rules: `{"src": ["` + member + `"], "dst": ["machine:db1"], "deny": ["private_access"], "ports": [25]}`},
		{name: "only 22 allowed, and denied", rules: `{"src": ["*"], "dst": ["tag:t"], "allow": ["private_access"], "ports": [22]}, {"src": ["*"], "dst": ["machine:db1"], "deny": ["private_access"], "ports": [22]}`},
		{name: "every default port allowed but one", rules: `{"src": ["*"], "dst": ["tag:t"], "allow": ["private_access"], "ports": [80, 443, "1024-5431", "5433-65535"]}`},
		{name: "every default port allowed", rules: `{"src": ["*"], "dst": ["tag:t"], "allow": ["private_access"]}`, policy: true},
		{name: "a deny for everybody", rules: `{"src": ["*"], "dst": ["machine:*"], "deny": ["private_access"]}`, blocked: true, everybody: true},
	} {
		f.save(`{"allow_private_access": true, "tags": {"tag:t": ["machine:db1"]}, "rules": [` + c.rules + `]}`)
		got, err := detail(f.owner, f.member)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(got.Items[1].Blocked, "private_access") != c.blocked || slices.Contains(got.Items[1].Policy, "private_access") != c.policy || slices.Contains(got.Items[0].Blocked, "private_access") != c.everybody {
			t.Errorf("%s: %+v", c.name, got.Items)
		}
	}
	for name, r := range map[string]MachineAccessChange{"nobody named": {MachineID: f.db1, Add: []string{"exec"}}, "nothing named": {MachineID: f.db1, Everyone: true},
		"given and taken": {MachineID: f.db1, Everyone: true, Add: []string{"exec"}, Remove: []string{"exec"}}, "no such action": {MachineID: f.db1, Everyone: true, Add: []string{"exit_node"}},
		"too many people": {MachineID: f.db1, AccountIDs: strings.Split(strings.Repeat("a,", 100)+"a", ","), Add: []string{"exec"}}} {
		if _, err := f.service.ChangeMachineAccess(f.ctx, f.owner, f.team, r); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
