package machineservices_test

import (
	"errors"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

// Who has machine_manage on a machine its team owns renames and unpublishes its own ports, wakes hosts, sets the front desk
// and offers it as an exit node. Publishing and everything else that opens something stays with owner and admins: a rule on
// all services gives whatever is published to everybody in it, the publisher too.
func TestMachineManageServicesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	rule := func(deny bool, subject, account string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,(SELECT count(*) FROM paperboat.workspace_policy_rules r WHERE r.policy_id=w.id),$2,$3,$4,'all_machines','','machine_manage',int4range(0,65536) FROM paperboat.workspace_policies w WHERE team_id=$1`, f.team, deny, subject, account)
	}
	nas, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeMachine, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	short, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindPort, Scope: wire.ScopeTopLevel, Name: "wiki", Port: 3000, MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	app := wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine}
	desk := wire.FrontDesk{Port: 8080, Scheme: "http"}
	upkeep := func(when, actor string, want error) {
		t.Helper()
		made, e := f.publish(f.owner, f.teamScope, app)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.s.ChangeService(f.ctx, actor, f.teamScope, made.ID, wire.ServiceChange{Name: "app2"}); !errors.Is(e, want) {
			t.Errorf("%s: rename: %v, want %v", when, e, want)
		}
		if e = f.s.UnpublishService(f.ctx, actor, f.teamScope, made.ID); !errors.Is(e, want) {
			t.Errorf("%s: unpublish: %v, want %v", when, e, want)
		}
		if want != nil {
			if e = f.s.UnpublishService(f.ctx, f.owner, f.teamScope, made.ID); e != nil {
				t.Fatal(e)
			}
		}
		if e = f.s.SetFrontDesk(f.ctx, actor, f.teamScope, f.machine, desk); !errors.Is(e, want) {
			t.Errorf("%s: front desk: %v, want %v", when, e, want)
		}
		if _, e = f.s.GetFrontDesk(f.ctx, actor, f.teamScope, f.machine); !errors.Is(e, want) {
			t.Errorf("%s: read the front desk: %v, want %v", when, e, want)
		}
		for _, offered := range []bool{true, false} {
			if e = f.s.SetExitNode(f.ctx, actor, f.teamScope, f.machine, offered); !errors.Is(e, want) {
				t.Errorf("%s: exit node %v: %v, want %v", when, offered, e, want)
			}
		}
	}
	upkeep("no rule", f.member, machineservices.ErrDenied)
	rule(false, "account", f.member)
	upkeep("machine_manage", f.member, nil)

	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,50,false,'all','','all_services','','private_access',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team)
	ssh := app
	ssh.Name, ssh.Port = "ssh", 8080
	if _, e = f.publish(f.member, f.teamScope, ssh); !errors.Is(e, machineservices.ErrDenied) {
		t.Errorf("machine_manage publishes under a rule on all services: %v", e)
	}
	f.exec(`DELETE FROM paperboat.workspace_policy_rules WHERE rule=50 AND policy_id=(SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, f.team)
	if _, e = f.publish(f.owner, f.teamScope, app); e != nil {
		t.Fatal(e)
	}
	moved, asShort := app, app
	moved.Port, asShort.Scope = 3000, wire.ScopeTopLevel
	for what, e := range map[string]error{
		"another port under the name": func() error { _, e := f.publish(f.member, f.teamScope, moved); return e }(),
		"a short name":                func() error { _, e := f.publish(f.member, f.teamScope, asShort); return e }(),
		"a host": func() error {
			_, e := f.publish(f.member, f.teamScope, wire.ServicePublish{Kind: wire.KindHost, Name: "tv", Target: "192.168.1.20", MachineID: f.machine})
			return e
		}(),
		"a network": func() error {
			_, e := f.publish(f.member, f.teamScope, wire.ServicePublish{Kind: wire.KindSubnet, Name: "lan", Target: "192.168.1.0/24", MachineID: f.machine})
			return e
		}(),
		"an app on a host": func() error {
			_, e := f.publish(f.member, f.teamScope, wire.ServicePublish{Kind: wire.KindHostPort, Name: "ui", Port: 80, On: nas.ID, MachineID: f.machine})
			return e
		}(),
		"rename a host": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, nas.ID, wire.ServiceChange{Name: "nas2"})
			return e
		}(),
		"move a host": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, nas.ID, wire.ServiceChange{Target: "192.168.1.11"})
			return e
		}(),
		"ports of a host": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, nas.ID, wire.ServiceChange{AddPorts: []string{"80"}})
			return e
		}(),
		"unpublish a host": f.s.UnpublishService(f.ctx, f.member, f.teamScope, nas.ID),
		"rename a short name": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, short.ID, wire.ServiceChange{Name: "x"})
			return e
		}(),
		"unpublish short name": f.s.UnpublishService(f.ctx, f.member, f.teamScope, short.ID),
		"scan the network":     f.s.RequestDiscovery(f.ctx, f.member, f.machine, false),
		"read a scan":          func() error { _, e := f.s.Discovered(f.ctx, f.member, f.teamScope, f.machine); return e }(),
	} {
		if !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("machine_manage: %s: %v, want denied", what, e)
		}
	}
	if e = f.s.WakeService(f.ctx, f.member, f.teamScope, nas.ID); !errors.Is(e, machineservices.ErrNoMAC) { // allowed; this one has no known card
		t.Errorf("machine_manage wakes a host: %v", e)
	}
	// A name somebody uses is not taken over.
	var taken *machineservices.NameTakenError
	page, e := f.s.ListServices(f.ctx, f.member, f.teamScope, machineservices.ServiceQuery{Limit: 50})
	if e != nil {
		t.Fatal(e)
	}
	may := map[string][2]bool{}
	for _, s := range page.Items {
		may[s.Name] = [2]bool{s.CanManage, s.CanMaintain}
		if s.Name == "app" {
			if _, e = f.s.ChangeService(f.ctx, f.member, f.teamScope, s.ID, wire.ServiceChange{Name: "nas"}); !errors.As(e, &taken) {
				t.Errorf("rename to a name in use: %v", e)
			}
		}
	}
	if len(may) != 3 || may["app"] != [2]bool{false, true} || may["nas"] != [2]bool{} || may["wiki"] != [2]bool{} {
		t.Errorf("listed with manage and maintain %v", may)
	}
	// Neither the service nor the front desk they set opens the port to them.
	if e = f.s.SetFrontDesk(f.ctx, f.member, f.teamScope, f.machine, desk); e != nil {
		t.Fatal(e)
	}
	var reaches bool
	if e = f.store.SQL().QueryRowContext(f.ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($1,$2,8080)) OR EXISTS(SELECT 1 FROM paperboat.machine_port_names n WHERE n.machine_id=$2 AND n.kind<>'port' AND paperboat.viewer_reaches_service($1,n.id))`, f.member, f.machine).Scan(&reaches); e != nil || reaches {
		t.Errorf("machine_manage reaches a port or service: %v %v", reaches, e)
	}
	if item, _ := f.item(f.member); len(item.Services)+len(item.PortNames)+len(item.FrontDesks)+len(item.LANServices) != 0 {
		t.Errorf("machine_manage is told of ports it does not reach: %+v", item)
	}

	f.exec(`DELETE FROM paperboat.machine_port_names WHERE machine_id=$1 AND name='app'`, f.machine)
	rule(true, "all", "")
	upkeep("a deny", f.member, machineservices.ErrDenied)
	upkeep("a deny, the owner", f.owner, nil)
	f.exec(`DELETE FROM paperboat.workspace_policy_rules WHERE action='machine_manage' AND deny AND policy_id=(SELECT id FROM paperboat.workspace_policies WHERE team_id=$1)`, f.team)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	upkeep("a member's own machine", f.member, machineservices.ErrDenied)
}
