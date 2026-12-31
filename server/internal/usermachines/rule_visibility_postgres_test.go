package usermachines

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Whoever a rule lets reach anything on a team machine sees it: its name and what they may use, no other detail. No rule,
// or the last one removed: the machine does not exist for them and their open connection is no longer allowed.
func TestARuleMakesItsMachineVisibleOnPostgres(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s := fmt.Sprint(time.Now().UnixNano())
	owner, member, team, machine, cli := "rv_owner_"+s, "rv_member_"+s, "rv-team-"+s, "rv_box_"+s, "rv_cli_"+s
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest(ARRAY[$1,$2]) u`, owner, member)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,last_seen_at,runtime_versions,configured_capabilities)
 VALUES($1,$2,$1,'office','linux','amd64','/secret/root','online','occupied',true,1,now(),'{"pb":"9.9.9"}','{terminal_host}')`, machine, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, member)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, team, machine, owner)
	exec(`INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) VALUES($1,$2)`, machine, team)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, team)
	exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) SELECT id,'tag:secret',$2 FROM paperboat.workspace_policies WHERE team_id=$1`, team, machine)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES('rv_nas_'||$3,'machine',$4,'nas',$1,$2,'host','192.168.1.10','22','127.100.128.1'),
 ('rv_printer_'||$3,'machine',$4,'printer',$1,$2,'host','192.168.1.11','22','127.100.128.2')`, machine, owner, s, team)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,'client','x','desktop','test',ARRAY['machines:connect'],'active',now(),now())`, cli, member)
	service := New(store, nil, Policy{}, nil)
	inTeam := workspace.WithContext(ctx, workspace.Scope{ID: team, TeamID: team})
	list := func(c context.Context, account string, opts InventoryOptions) []UserMachine {
		t.Helper()
		opts.Limit = 10
		items, total, _, err := service.ListInventory(c, account, opts)
		if err != nil || total != len(items) {
			t.Fatalf("list: %d of %d %v", len(items), total, err)
		}
		return items
	}
	told := func() bool {
		t.Helper()
		var yes bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT $2=ANY(paperboat.machines_audience_accounts(ARRAY[$1]))`, machine, member).Scan(&yes); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	rule := func(target, id, action, ports string) {
		t.Helper()
		exec(`DELETE FROM paperboat.workspace_policy_rules WHERE policy_id=(SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, team)
		if action != "" {
			exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,0,false,'account',$2,$3,$4,$5,$6::int4range FROM paperboat.workspace_policies WHERE team_id=$1`, team, member, target, id, action, ports)
		}
		exec(`UPDATE paperboat.workspace_policies SET version=version+1 WHERE team_id=$1`, team)
	}
	hidden := func(why string) {
		t.Helper()
		for name, c := range map[string]context.Context{"team": inTeam, "every workspace": ctx} {
			if items := list(c, member, InventoryOptions{}); len(items) != 0 {
				t.Errorf("%s: listed in %s: %+v", why, name, items)
			}
			if _, err := service.Get(c, member, machine); !errors.Is(err, ErrNotFound) {
				t.Errorf("%s: get in %s: %v, want not found", why, name, err)
			}
		}
		if told() {
			t.Errorf("%s: told of the machine's changes", why)
		}
	}
	hidden("no rule")
	const all = "[1,65536)"
	for _, c := range []struct {
		name, target, id, action, ports string
		reach                           MachineReach
		permissions                     []string
	}{
		{"one port", "machine", machine, "private_access", "[8080,8081)", MachineReach{Ports: "8080", Services: []string{}}, []string{"private_access"}},
		{"exit node", "machine", machine, "exit_node", all, MachineReach{ExitNode: true, Services: []string{}}, []string{"exit_node"}},
		{"one service", "service", "rv_nas_" + s, "private_access", all, MachineReach{Services: []string{"nas"}}, []string{"private_access"}},
		{"recordings", "machine", machine, "recording_view", all, MachineReach{Services: []string{}}, []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rule(c.target, c.id, c.action, c.ports)
			for name, scope := range map[string]context.Context{"team": inTeam, "every workspace": ctx} {
				items := list(scope, member, InventoryOptions{})
				if len(items) != 1 {
					t.Fatalf("%s: %d machines, want the one the rule names", name, len(items))
				}
				got := items[0]
				if got.Alias != "office" || got.Reach == nil || !reflect.DeepEqual(*got.Reach, c.reach) || !slices.Equal(got.Permissions, c.permissions) {
					t.Errorf("%s: %q reach %+v permissions %v, want %+v %v", name, got.Alias, got.Reach, got.Permissions, c.reach, c.permissions)
				}
				one, err := service.Get(scope, member, machine)
				if err != nil {
					t.Fatal(err)
				}
				for from, m := range map[string]UserMachine{"list": got, "get": one} {
					data, _ := json.Marshal(m)
					for _, secret := range []string{"linux", "amd64", "/secret", "9.9.9", "tag:secret", "last_seen_at", "printer", "192.168", `"ssh"`} {
						if strings.Contains(string(data), secret) {
							t.Errorf("%s %s shows %q: %s", name, from, secret, data)
						}
					}
				}
				// Filters by a hidden detail do not reveal it.
				if n := len(list(scope, member, InventoryOptions{Platform: "linux"})) + len(list(scope, member, InventoryOptions{Tag: "secret"})) + len(list(scope, member, InventoryOptions{Source: "direct"})); n != 0 {
					t.Errorf("%s: a filter by system, tag or source found the machine", name)
				}
				if sum, err := service.Summary(scope, member); err != nil || sum.Total != 1 || sum.ByPlatform["linux"] != 0 {
					t.Errorf("%s: summary %+v %v", name, sum, err)
				}
			}
			if !told() {
				t.Error("not told of the machine's changes")
			}
		})
	}
	// The owner still sees everything, and so does a member with one of the machine actions.
	if got, err := service.Get(inTeam, owner, machine); err != nil || got.Reach != nil || got.Platform != "linux" {
		t.Errorf("owner: %+v %v", got, err)
	}
	rule("machine", machine, "terminal", all)
	if got, err := service.Get(inTeam, member, machine); err != nil || got.Reach != nil || got.Platform != "linux" || got.ExitNodeOffered != true {
		t.Errorf("member with terminal: %+v %v", got, err)
	}
	// An exit rule on a machine that offers none gives nothing to use.
	rule("machine", machine, "exit_node", all)
	exec(`UPDATE paperboat.machine_exit_offers SET team_id=NULL WHERE machine_id=$1`, machine)
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	for name, c := range map[string]struct {
		scope   context.Context
		offered bool
		where   []string
	}{"the team": {inTeam, false, nil}, "Personal": {personal, true, nil}, "no workspace": {ctx, true, []string{"personal"}}} {
		got := list(c.scope, owner, InventoryOptions{})
		if len(got) != 1 || got[0].ExitNodeOffered != c.offered || !slices.Equal(got[0].ExitWorkspaces, c.where) || slices.Contains(got[0].Permissions, "exit_node") != c.offered {
			t.Errorf("offered in Personal, read in %s: %+v", name, got)
		}
	}
	if items := list(inTeam, member, InventoryOptions{}); len(items) != 0 {
		t.Errorf("a rule for an exit node nobody offers shows the machine: %+v", items)
	}
	// The last rule removed: gone again, and the open connection is refused.
	rule("machine", machine, "private_access", "[8080,8081)")
	session := "rv_session_" + s
	exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,capabilities,team_id,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence)
 SELECT 'control_plane_signed',$1,$2,$3,$2,$4,'https://machine.example.test',now()+interval '1 hour','{private_access}',a.team_id,8080,a.source_kind,a.source_id,a.source_generation,paperboat.machine_service_team_fence($3,$2,a.source_kind,a.source_id,a.team_id)
 FROM paperboat.machine_service_authorities($3,$2,8080) a`, session, machine, member, cli)
	open := func() bool {
		t.Helper()
		var yes bool
		if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.machine_service_session_allowed($1)`, session).Scan(&yes); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if !open() {
		t.Fatal("the rule's port does not open")
	}
	rule("", "", "", "")
	hidden("last rule removed")
	if open() {
		t.Error("the connection stays allowed after the last rule was removed")
	}
}
