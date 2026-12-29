package machineservices_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// One machine, its owner's and shared into two teams: each workspace has its own services, names and front desk there,
// under the same names, and nobody in a team is told of, reaches or changes another workspace's.
func TestAMachineServesEachWorkspaceItsOwnOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	team2, other := f.team+"-2", f.member+"-2"
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, other)
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team2, f.owner)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team2)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team2, f.owner, other)
	scopes := map[string]workspace.Scope{"personal": f.personal, f.team: f.teamScope, team2: {ID: team2, TeamID: team2}}
	all := []string{"personal", f.team, team2}
	targets := map[string]string{"personal": "192.168.1.10", f.team: "192.168.1.11", team2: "192.168.1.12"}
	apps := map[string]int{"personal": 3000, f.team: 8080, team2: 3000}
	desks := map[string]wire.FrontDesk{"personal": {Port: 8080, Scheme: "http"}, f.team: {Port: 443, Scheme: "https"}, team2: {Port: 3000, Scheme: "http"}}
	nas := map[string]wire.Service{}
	for _, team := range all[1:] { // everyone in a team may use everything of it
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, team, f.machine, f.owner)
		f.exec(`WITH p AS (INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true) RETURNING id)
 INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,k.n,false,'all','',k.kind,'','private_access',int4range(1,65536) FROM p,(VALUES (0,'all_services'),(1,'all_machines')) k(n,kind)`, team)
	}
	for _, ws := range all {
		var e error
		if nas[ws], e = f.publish(f.owner, scopes[ws], wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: targets[ws], Ports: "22", MachineID: f.machine}); e != nil {
			t.Fatalf("nas in %s: %v", ws, e)
		}
		if _, e = f.publish(f.owner, scopes[ws], wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: apps[ws], MachineID: f.machine}); e != nil {
			t.Fatalf("app in %s: %v", ws, e)
		}
		if e = f.s.SetFrontDesk(f.ctx, f.owner, scopes[ws], f.machine, desks[ws]); e != nil {
			t.Fatalf("front desk in %s: %v", ws, e)
		}
	}
	// sees checks that actor is told of exactly what these workspaces have.
	sees := func(when, actor string, workspaces ...string) {
		t.Helper()
		item, _ := f.item(actor)
		var hosts, names, front, want []string
		for _, s := range item.LANServices {
			hosts = append(hosts, s.Workspace+" "+s.Target)
		}
		for _, n := range item.PortNames {
			if n.Port != apps[n.Workspace] {
				t.Errorf("%s: %s is told port %d is app in %s", when, actor, n.Port, n.Workspace)
			}
			names = append(names, n.Workspace)
		}
		for _, d := range item.FrontDesks {
			if d.FrontDesk != desks[d.Workspace] {
				t.Errorf("%s: %s is told the front desk %+v", when, actor, d)
			}
			front = append(front, d.Workspace)
		}
		for _, ws := range workspaces {
			want = append(want, ws+" "+targets[ws])
		}
		for _, list := range [][]string{hosts, names, front, want, workspaces} {
			slices.Sort(list)
		}
		if !slices.Equal(hosts, want) || !slices.Equal(names, workspaces) || !slices.Equal(front, workspaces) {
			t.Errorf("%s: %s sees services %q, names of %q, front desks of %q; want those of %q", when, actor, hosts, names, front, workspaces)
		}
	}
	sees("published", f.owner, slices.Clone(all)...)
	sees("published", f.member, f.team)
	sees("published", other, team2)
	for _, ws := range all {
		page, e := f.s.ListServices(f.ctx, f.owner, scopes[ws], machineservices.ServiceQuery{Limit: 50, Q: "nas"})
		if e != nil || page.Total != 1 || page.Items[0].Target != targets[ws] {
			t.Errorf("%s lists %+v %v", ws, page.Items, e)
		}
		for _, actor := range []string{f.member, other} {
			var reaches bool
			if e := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.viewer_reaches_service($1,$2)`, actor, nas[ws].ID).Scan(&reaches); e != nil || reaches != (actor == f.member && ws == f.team || actor == other && ws == team2) {
				t.Errorf("%s reaches the one of %s: %v %v", actor, ws, reaches, e)
			}
		}
	}
	// Another workspace's service is not there, also for who manages both, nor for a member of the team.
	for _, id := range []string{nas["personal"].ID, nas[team2].ID} {
		for _, actor := range []string{f.owner, f.member} {
			if _, e := f.s.ChangeService(f.ctx, actor, f.teamScope, id, wire.ServiceChange{Name: "x"}); !errors.Is(e, machineservices.ErrServiceNotFound) {
				t.Errorf("%s renames another workspace's service: %v", actor, e)
			}
			if e := f.s.UnpublishService(f.ctx, actor, f.teamScope, id); !errors.Is(e, machineservices.ErrServiceNotFound) {
				t.Errorf("%s unpublishes another workspace's service: %v", actor, e)
			}
		}
	}
	if e := f.s.SetFrontDesk(f.ctx, f.member, f.personal, f.machine, desks[f.team]); !errors.Is(e, machineservices.ErrDenied) {
		t.Errorf("a member sets the owner's front desk: %v", e)
	}
	// Who is in both teams but reaches a port through one alone is told nothing of the other's names and front desk.
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true)`, team2, f.member)
	f.exec(`UPDATE paperboat.workspace_policies SET allow_private_access=false WHERE team_id=$1`, team2)
	sees("private access off in the other team", f.member, f.team)
	f.exec(`UPDATE paperboat.workspace_policies SET allow_private_access=true WHERE team_id=$1`, team2)
	// An API token of one workspace does not see another's app, though its machine and port are the same.
	token := "tok_ws_" + f.machine
	f.exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES($1,$2,$3,'ci',sha256(convert_to($1::text,'UTF8')),'[{"dst":["machine:*"],"allow":["private_access"]}]',now()+interval '1 day')`, token, f.owner, team2)
	f.exec(`INSERT INTO paperboat.api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports) VALUES($1,0,'machine',$2,'private_access','[1,65535]')`, token, f.machine)
	for _, ws := range all {
		var byToken, here bool
		if e := f.store.SQL().QueryRowContext(f.ctx, `SELECT paperboat.api_token_scope_sees_item($1,'service',n.id),paperboat.workspace_sees_item($2,$3,'service',n.id) FROM paperboat.machine_port_names n
 WHERE n.machine_id=$4 AND n.name='app' AND coalesce(n.owner_team_id,'personal')=$5`, token, f.owner, team2, f.machine, ws).Scan(&byToken, &here); e != nil || byToken != (ws == team2) || here != (ws == team2) {
			t.Errorf("a token of %s and the app of %s: token %v, workspace %v (%v)", team2, ws, byToken, here, e)
		}
	}
	// The machine is asked about each workspace's device.
	if requests, e := f.s.LANRequests(f.ctx, f.machine); e != nil || len(requests.Probes) != 3 {
		t.Errorf("probes %+v %v, want one for each workspace", requests.Probes, e)
	}
	// A scan labels only the selected workspace's published hosts.
	if e := f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); e != nil {
		t.Fatal(e)
	}
	scanRequests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || scanRequests.Discovery == nil {
		t.Fatalf("discovery requests %+v %v", scanRequests, e)
	}
	now := time.Now().UTC()
	var neighbors []wire.Neighbor
	for _, ws := range all {
		neighbors = append(neighbors, wire.Neighbor{IP: targets[ws], Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now})
	}
	if e := f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: scanRequests.Discovery.RequestedAt, Items: neighbors}); e != nil {
		t.Fatal(e)
	}
	for _, ws := range all {
		d, e := f.s.Discovered(f.ctx, f.owner, scopes[ws], f.machine)
		if e != nil || len(d.Items) != 3 {
			t.Fatalf("discovered in %s: %+v %v", ws, d, e)
		}
		for _, item := range d.Items {
			wantID := ""
			if item.IP == targets[ws] {
				wantID = nas[ws].ID
			}
			if item.PublishedServiceID != wantID {
				t.Errorf("discovered %s in %s: published %q, want %q", item.IP, ws, item.PublishedServiceID, wantID)
			}
		}
	}
	// A change in one workspace changes nothing in the others.
	desks[f.team] = wire.FrontDesk{Port: 8443, Scheme: "https"}
	if e := f.s.SetFrontDesk(f.ctx, f.owner, f.teamScope, f.machine, desks[f.team]); e != nil {
		t.Fatal(e)
	}
	sees("a changed front desk", f.owner, slices.Clone(all)...)
	// Unshared, the machine keeps nothing of that team, and shared again it starts with nothing.
	for _, shared := range []bool{false, true} {
		f.exec(`UPDATE paperboat.team_resource_bindings SET active=$3 WHERE team_id=$1 AND resource_id=$2`, team2, f.machine, shared)
		sees("unshared from the other team", f.owner, "personal", f.team)
		sees("unshared from the other team", other)
		if !shared {
			if _, e := f.s.Discovered(f.ctx, f.owner, scopes[team2], f.machine); !errors.Is(e, machineservices.ErrDenied) {
				t.Errorf("discovered in %s after unsharing: %v", team2, e)
			}
		}
	}
	// Moved into the team, the machine takes its Personal services along: the team's nas keeps its name, the other gets one
	// of its own, and the team's front desk stays.
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	page, e := f.s.ListServices(f.ctx, f.owner, f.teamScope, machineservices.ServiceQuery{Limit: 50, Q: "nas"})
	if e != nil || page.Total != 2 {
		t.Fatalf("after the move %+v %v", page.Items, e)
	}
	addresses := map[string]bool{}
	for _, s := range page.Items {
		addresses[s.Address] = true
		if kept := s.ID == nas[f.team].ID; kept != (s.Name == "nas") || !strings.HasPrefix(s.Name, "nas") {
			t.Errorf("after the move %s is named %q", s.Target, s.Name)
		}
	}
	if item, _ := f.item(f.member); len(addresses) != 2 || len(item.FrontDesks) != 1 || item.FrontDesks[0].FrontDesk != desks[f.team] {
		t.Errorf("after the move: addresses %v, front desks %+v", addresses, item.FrontDesks)
	}
	if page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 50}); e != nil || page.Total != 0 {
		t.Errorf("left in Personal: %+v %v", page.Items, e)
	}
	if _, e := f.s.Discovered(f.ctx, f.owner, f.personal, f.machine); !errors.Is(e, machineservices.ErrDenied) {
		t.Errorf("discovered in Personal after moving to %s: %v", f.team, e)
	}
}
