package machineservices_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machinealias"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
)

type servicesFixture struct {
	t                      *testing.T
	ctx                    context.Context
	store                  *db.DB
	s                      *machineservices.Service
	owner, member, machine string
	environment, team      string
	personal, teamScope    workspace.Scope
}

func newServicesFixture(t *testing.T) *servicesFixture {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if e := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); e != nil {
		t.Fatal(e)
	}
	store, e := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if e = db.Migrate(context.Background(), store); e != nil {
			t.Fatal(e)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	f := &servicesFixture{t: t, ctx: ctx, store: store, s: machineservices.New(store, "local.example.test"),
		owner: "pn-owner-" + suffix, member: "pn-member-" + suffix, machine: "pn-machine-" + suffix, environment: "pn-env-" + suffix, team: "pn-team-" + suffix}
	f.personal, f.teamScope = workspace.Scope{ID: "personal"}, workspace.Scope{ID: f.team, TeamID: f.team}
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active'),($2,$2,$2||'@invalid.test','active')`, f.owner, f.member)
	f.addMachine(f.machine, "office")
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, f.team, f.owner)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, f.team)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, f.team, f.owner, f.member)
	snapshot := wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-012345678901", StartedAt: time.Now().UTC().Add(-time.Minute), Generation: 1,
		Services: []wire.Port{{Port: 3000, AddressFamily: "ipv4"}, {Port: 8080, AddressFamily: "ipv4"}}}
	if _, e = f.s.RecordMachineServices(ctx, f.environment, f.machine, snapshot, time.Now().UTC()); e != nil {
		t.Fatal(e)
	}
	f.exec(`UPDATE paperboat.machine_service_snapshots SET expires_at=now()+interval '1 hour' WHERE machine_id=$1`, f.machine)
	return f
}

func (f *servicesFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, e := f.store.SQL().ExecContext(f.ctx, q, args...); e != nil {
		f.t.Fatal(e)
	}
}

func (f *servicesFixture) addMachine(id, alias string) {
	f.t.Helper()
	f.exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, id+"-env", f.owner)
	if id == f.machine {
		f.environment = id + "-env"
	}
	f.exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,personal_auto_enabled)
 VALUES($1,$2,$3,$4,'linux','amd64','/workspace','online','occupied',true,1,true)`, id, f.owner, id+"-env", alias)
}

func (f *servicesFixture) publish(actor string, scope workspace.Scope, in wire.ServicePublish) (wire.Service, error) {
	f.t.Helper()
	return f.s.PublishService(f.ctx, actor, scope, in)
}

func (f *servicesFixture) mustPublish(in wire.ServicePublish) wire.Service {
	f.t.Helper()
	out, e := f.publish(f.owner, f.personal, in)
	if e != nil {
		f.t.Fatalf("publish %+v: %v", in, e)
	}
	return out
}

func (f *servicesFixture) item(actor string) (wire.Item, bool) {
	f.t.Helper()
	items, e := f.s.List(f.ctx, actor)
	if e != nil {
		f.t.Fatal(e)
	}
	for _, item := range items {
		if item.MachineID == f.machine {
			return item, true
		}
	}
	return wire.Item{}, false
}

func (f *servicesFixture) get(id string) wire.Service {
	f.t.Helper()
	page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 200})
	if e != nil {
		f.t.Fatal(e)
	}
	for _, s := range page.Items {
		if s.ID == id {
			return s
		}
	}
	f.t.Fatalf("service %s not listed", id)
	return wire.Service{}
}

func (f *servicesFixture) serviceNamed(name string) wire.Service {
	f.t.Helper()
	page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Q: name, Limit: 200})
	if e != nil || len(page.Items) != 1 {
		f.t.Fatalf("%s: %+v %v", name, page, e)
	}
	return page.Items[0]
}

// Port services keep the named-port rules: stored on the server, delivered only for listed ports, machine names beat
// all-machines names, a short name and a machine's name never
// mean two things, and only managers (machine services, front desk) or workspace admins (all-machines, top-level names) change them.
func TestPortServicesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	app := f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine})
	if app.FQDN != "app.office.local.example.test" || !app.CanManage || !app.ReachableByYou || app.CreatedBy.ID != f.owner {
		t.Fatalf("app %+v", app)
	}
	for _, in := range []wire.ServicePublish{{Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "app", Port: 3000}, {Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "db", Port: 3000},
		{Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "hidden", Port: 9999}, {Kind: wire.KindPort, Scope: wire.ScopeTopLevel, Name: "jelly", Port: 8080, MachineID: f.machine}} {
		f.mustPublish(in)
	}
	for name, c := range map[string]struct {
		actor string
		scope workspace.Scope
		in    wire.ServicePublish
		want  error
	}{
		"top-level machine name": {f.owner, f.personal, wire.ServicePublish{Kind: wire.KindPort, Scope: wire.ScopeTopLevel, Name: "office", Port: 8080, MachineID: f.machine}, machineservices.ErrNameIsMachine},
		"numeric name":           {f.owner, f.personal, wire.ServicePublish{Kind: wire.KindPort, Name: "8080", Port: 8080, MachineID: f.machine}, wire.ErrInvalid},
		"non-manager":            {f.member, f.personal, wire.ServicePublish{Kind: wire.KindPort, Name: "x", Port: 8080, MachineID: f.machine}, machineservices.ErrDenied},
		"team member all":        {f.member, f.teamScope, wire.ServicePublish{Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "x", Port: 8080}, machineservices.ErrDenied},
	} {
		if _, e := f.publish(c.actor, c.scope, c.in); !errors.Is(e, c.want) {
			t.Errorf("%s: %v, want %v", name, e, c.want)
		}
	}
	if _, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "x", Port: 8080}); e != nil {
		t.Fatalf("all-machines name by the team owner: %v", e)
	}
	if e := f.s.SetFrontDesk(f.ctx, f.member, f.personal, f.machine, wire.FrontDesk{Port: 443, Scheme: "https"}); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("front desk by a non-manager: %v", e)
	}
	got, _ := f.item(f.owner)
	if want := []wire.PortName{{Name: "jelly", Port: 8080, Workspace: "personal"}, {Name: "app", Port: 8080, Workspace: "personal"}, {Name: "db", Port: 3000, Workspace: "personal"}}; !reflect.DeepEqual(got.PortNames, want) {
		t.Fatalf("port names %+v, want %+v", got.PortNames, want)
	}
	if want := []wire.PortName{{Name: "jelly", Port: 8080, Workspace: "personal"}}; !reflect.DeepEqual(got.TopLevelNames, want) || len(got.FrontDesks) != 0 {
		t.Fatalf("top-level %+v front desk %+v", got.TopLevelNames, got.FrontDesks)
	}
	if e := f.s.SetFrontDesk(f.ctx, f.owner, f.personal, f.machine, wire.FrontDesk{Port: 443, Scheme: "https"}); e != nil {
		t.Fatal(e)
	}
	// Publishing the same port service again moves it; a port service has no ports to add.
	f.exec(`WITH p AS (INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:x') RETURNING id)
 INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_port)
 SELECT id,0,true,'all','','service',$2,'private_access',int4range(1,65536),$3,'port',8080 FROM p`, f.team, app.ID, f.machine)
	if moved := f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 3000, MachineID: f.machine}); moved.ID != app.ID || moved.Port != 3000 {
		t.Fatalf("move %+v", moved)
	}
	f.exec(`DO $$ BEGIN IF NOT EXISTS(SELECT 1 FROM paperboat.workspace_policy_rules WHERE service_port=3000) THEN RAISE EXCEPTION 'the deny stayed on the old port'; END IF; END $$`)
	f.exec(`DELETE FROM paperboat.workspace_policies WHERE team_id=$1`, f.team)
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, app.ID, wire.ServiceChange{AddPorts: []string{"22"}}); !errors.Is(e, wire.ErrInvalid) {
		t.Fatalf("ports on a port service: %v", e)
	}
	if e := f.s.UnpublishService(f.ctx, f.owner, f.personal, app.ID); e != nil {
		t.Fatal(e)
	}
	got, _ = f.item(f.owner)
	if want := []wire.PortName{{Name: "jelly", Port: 8080, Workspace: "personal"}, {Name: "app", Port: 3000, Workspace: "personal"}, {Name: "db", Port: 3000, Workspace: "personal"}}; !reflect.DeepEqual(got.PortNames, want) || !slices.Equal(got.FrontDesks, []wire.WorkspaceFrontDesk{{Workspace: "personal", FrontDesk: wire.FrontDesk{Port: 443, Scheme: "https"}}}) {
		t.Fatalf("after unpublish: names %+v front desk %+v", got.PortNames, got.FrontDesks)
	}
	if jelly := f.serviceNamed("jelly"); !slices.Equal(jelly.Names, []string{"jelly", "jelly.office"}) || jelly.FQDN != "jelly.local.example.test" {
		t.Fatalf("jelly %+v", jelly)
	}
	page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 200})
	if e != nil {
		t.Fatal(e)
	}
	if page.Total != 4 || len(page.Items) != 4 {
		t.Fatalf("services %+v", page)
	}
	if e = f.s.UnpublishService(f.ctx, f.member, f.personal, page.Items[0].ID); !errors.Is(e, machineservices.ErrServiceNotFound) {
		t.Fatalf("unpublish from another workspace: %v", e)
	}
}

// Host and subnet services: one name list per machine (a clash names the holder), a per-workspace client address,
// canonical ports that grow by publishing again, the common-port check, add/remove ports, rename and paging.
func TestLANServicesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine})
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeMachine, Name: "nas", Target: "192.168.1.10", Ports: "443,22", MachineID: f.machine})
	if nas.Address != "127.100.128.1" || nas.Ports != "22,443" || !nas.PortsChecking || nas.FQDN != "nas.office.local.example.test" || !nas.ReachableByYou || !nas.CanManage || nas.Scope != wire.ScopeMachine {
		t.Fatalf("nas %+v", nas)
	}
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	if lab.Address != "" || lab.Ports != "" || lab.PortsChecking {
		t.Fatalf("lab %+v", lab)
	}
	printer := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "printer", Target: "printer.home.example", Ports: "631", MachineID: f.machine})
	if printer.Address != "127.100.128.2" {
		t.Fatalf("printer %+v", printer)
	}
	var taken *machineservices.NameTakenError
	if _, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindHost, Name: "app", Target: "192.168.1.12", MachineID: f.machine}); !errors.As(e, &taken) || taken.Holder() != "port 8080" {
		t.Fatalf("LAN service over a port name: %v", e)
	}
	if _, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.99", MachineID: f.machine}); !errors.As(e, &taken) || taken.Holder() != "host 192.168.1.10" {
		t.Fatalf("another target under a taken name: %v", e)
	}
	if _, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindPort, Name: "lab", Port: 9000, MachineID: f.machine}); !errors.As(e, &taken) || taken.Holder() != "subnet 10.0.0.0/24" {
		t.Fatalf("port name over a subnet: %v", e)
	}
	for name, c := range map[string]struct {
		actor string
		in    wire.ServicePublish
		want  error
	}{
		"metadata":     {f.owner, wire.ServicePublish{Kind: wire.KindHost, Name: "md", Target: "169.254.169.254", MachineID: f.machine}, wire.ErrTargetRefused},
		"loopback":     {f.owner, wire.ServicePublish{Kind: wire.KindHost, Name: "lo", Target: "127.0.0.1", MachineID: f.machine}, wire.ErrTargetRefused},
		"mdns name":    {f.owner, wire.ServicePublish{Kind: wire.KindHost, Name: "pr", Target: "printer.local", MachineID: f.machine}, wire.ErrTargetRefused},
		"all ports":    {f.owner, wire.ServicePublish{Kind: wire.KindHost, Name: "x", Target: "192.168.1.30", Ports: "all", MachineID: f.machine}, wire.ErrInvalid},
		"wide subnet":  {f.owner, wire.ServicePublish{Kind: wire.KindSubnet, Name: "x", Target: "10.0.0.0/8", MachineID: f.machine}, wire.ErrInvalid},
		"all machines": {f.owner, wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeAllMachines, Name: "x", Target: "192.168.1.30", MachineID: f.machine}, wire.ErrInvalid},
		"short subnet": {f.owner, wire.ServicePublish{Kind: wire.KindSubnet, Scope: wire.ScopeTopLevel, Name: "x", Target: "10.9.0.0/24", MachineID: f.machine}, wire.ErrInvalid},
		"non-manager":  {f.member, wire.ServicePublish{Kind: wire.KindHost, Name: "x", Target: "192.168.1.30", MachineID: f.machine}, machineservices.ErrDenied},
	} {
		if _, e := f.publish(c.actor, f.personal, c.in); !errors.Is(e, c.want) {
			t.Errorf("%s: %v, want %v", name, e, c.want)
		}
	}
	// The same service again adds ports and keeps id and address.
	again := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "8080", MachineID: f.machine})
	if again.ID != nas.ID || again.Address != nas.Address || again.Ports != "22,443,8080" {
		t.Fatalf("publish again %+v", again)
	}
	// The machine is asked to check both hosts' common ports and to scan the subnet; a result for another request is refused.
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil {
		t.Fatal(e)
	}
	probes := map[string]wire.ProbeRequest{}
	for _, p := range requests.Probes {
		probes[p.ServiceID] = p
	}
	if len(probes) != 2 || probes[nas.ID].Target != "192.168.1.10" || probes[printer.ID].Target != "printer.home.example" || requests.Discovery == nil {
		t.Fatalf("requests %+v", requests)
	}
	if e = f.s.RecordProbe(f.ctx, f.machine, wire.ProbeReport{ServiceID: nas.ID, Target: "192.168.1.10", RequestedAt: probes[nas.ID].RequestedAt.Add(-time.Second), OpenPorts: []int{80}}); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("stale probe result: %v", e)
	}
	if e = f.s.RecordProbe(f.ctx, f.machine+"-other", wire.ProbeReport{ServiceID: nas.ID, Target: "192.168.1.10", RequestedAt: probes[nas.ID].RequestedAt, OpenPorts: []int{80}}); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("probe result from another machine: %v", e)
	}
	if e = f.s.RecordProbe(f.ctx, f.machine, wire.ProbeReport{ServiceID: nas.ID, Target: "192.168.1.10", RequestedAt: probes[nas.ID].RequestedAt, OpenPorts: []int{80, 22}}); e != nil {
		t.Fatal(e)
	}
	if got := f.get(nas.ID); got.Ports != "22,80,443,8080" || got.PortsChecking {
		t.Fatalf("after probe %+v", got)
	}
	changed, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{AddPorts: []string{"5498", "9000-9010"}, RemovePorts: []string{"8080", "9005"}})
	if e != nil || changed.Ports != "22,80,443,5498,9000-9004,9006-9010" {
		t.Fatalf("change ports %+v %v", changed, e)
	}
	for name, change := range map[string]wire.ServiceChange{"empty": {}, "all": {AddPorts: []string{"all"}}, "bad name": {Name: "Bad"}, "too many": {AddPorts: []string{"1-2000"}}} {
		if _, e = f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, change); !errors.Is(e, wire.ErrInvalid) {
			t.Errorf("change %s: %v", name, e)
		}
	}
	if _, e = f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Name: "printer"}); !errors.As(e, &taken) || taken.Holder() != "host printer.home.example" {
		t.Fatalf("rename onto a taken name: %v", e)
	}
	if _, e = f.s.ChangeService(f.ctx, f.member, f.personal, nas.ID, wire.ServiceChange{Name: "storage"}); !errors.Is(e, machineservices.ErrServiceNotFound) {
		t.Fatalf("rename from another workspace: %v", e)
	}
	renamed, e := f.s.ChangeService(f.ctx, f.owner, f.personal, nas.ID, wire.ServiceChange{Name: "storage"})
	if e != nil || renamed.Name != "storage" || renamed.Address != nas.Address || renamed.FQDN != "storage.office.local.example.test" {
		t.Fatalf("rename %+v %v", renamed, e)
	}
	// Addresses are unique per workspace across machines; a freed one is not given to another host until the pool is used up.
	f.addMachine(f.machine+"-2", "lab2")
	other := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.2.10", MachineID: f.machine + "-2"})
	if other.Address != "127.100.128.3" {
		t.Fatalf("second machine address %+v", other)
	}
	if e = f.s.UnpublishService(f.ctx, f.owner, f.personal, printer.ID); e != nil {
		t.Fatal(e)
	}
	if reused := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "tv", Target: "192.168.2.11", MachineID: f.machine + "-2"}); reused.Address != "127.100.128.4" {
		t.Fatalf("a freed address now means another host: %+v", reused)
	}
	// Paging: total counts every match, the cursor continues without repeats, filters narrow.
	seen := map[string]bool{}
	q := machineservices.ServiceQuery{Limit: 2}
	for pages := 0; ; pages++ {
		page, e := f.s.ListServices(f.ctx, f.owner, f.personal, q)
		if e != nil || page.Total != 5 || pages > 3 {
			t.Fatalf("page %+v %v", page, e)
		}
		for _, s := range page.Items {
			if seen[s.ID] {
				t.Fatalf("repeated %s", s.ID)
			}
			seen[s.ID] = true
		}
		if !page.More {
			break
		}
		q.AfterKey, q.After = page.NextKey, page.NextID
	}
	if len(seen) != 5 {
		t.Fatalf("paged %d services, want 5", len(seen))
	}
	if page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 50, MachineID: f.machine + "-2"}); e != nil || page.Total != 2 {
		t.Fatalf("machine filter %+v %v", page, e)
	}
	if page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{Limit: 50, Q: "192.168.1"}); e != nil || page.Total != 1 || page.Items[0].ID != nas.ID {
		t.Fatalf("q filter %+v %v", page, e)
	}
}

// A host is named after the workspace by default. The name is never moved to another machine or target by publishing it
// again, needs a workspace admin who manages the machine, tells nobody without access anything, and goes back under the
// machine when that leaves the workspace.
func TestAHostIsNamedAfterTheWorkspaceOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	second, mine := f.machine+"-2", f.machine+"-3"
	f.addMachine(second, "lab")
	f.addMachine(mine, "mine")
	for _, id := range []string{f.machine, second} {
		f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, id, f.team)
		f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, id, f.owner)
	}
	host := wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine}
	nas, e := f.publish(f.owner, f.teamScope, host)
	if e != nil || nas.Scope != wire.ScopeTopLevel || nas.FQDN != "nas.local.example.test" || !nas.CanManage || nas.Address == "" {
		t.Fatalf("nas %+v %v", nas, e)
	}
	with := func(change func(*wire.ServicePublish)) wire.ServicePublish {
		in := host
		change(&in)
		return in
	}
	var taken *machineservices.NameTakenError
	for name, in := range map[string]wire.ServicePublish{
		"another target":          with(func(in *wire.ServicePublish) { in.Target = "192.168.1.99" }),
		"another machine":         with(func(in *wire.ServicePublish) { in.MachineID, in.Target = second, "192.168.1.99" }),
		"the target through both": with(func(in *wire.ServicePublish) { in.MachineID = second }),
		"an app":                  {Kind: wire.KindPort, Scope: wire.ScopeTopLevel, Name: "nas", Port: 8080, MachineID: f.machine},
		"an app elsewhere":        {Kind: wire.KindPort, Scope: wire.ScopeTopLevel, Name: "nas", Port: 8080, MachineID: second},
		"an app of the machine":   {Kind: wire.KindPort, Name: "nas", Port: 8080, MachineID: f.machine},
	} {
		if _, e := f.publish(f.owner, f.teamScope, in); !errors.As(e, &taken) || taken.Holder() != "host 192.168.1.10" {
			t.Errorf("%s under the name of a host: %v", name, e)
		}
	}
	if _, e := f.publish(f.owner, f.teamScope, with(func(in *wire.ServicePublish) { in.Name, in.Target = "lab", "192.168.1.98" })); !errors.Is(e, machineservices.ErrNameIsMachine) {
		t.Errorf("a machine's name: %v", e)
	}
	// Nothing of a team's stands on a machine that is not in it.
	other := wire.ServicePublish{Kind: wire.KindHost, Name: "cam", Target: "192.168.1.20", MachineID: mine}
	for _, other.Scope = range []string{"", wire.ScopeMachine, wire.ScopeTopLevel} {
		if _, e := f.publish(f.owner, f.teamScope, other); !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("%q on a machine outside the team: %v", other.Scope, e)
		}
	}
	// A member who may do nothing here learns nothing, also not through a list; a rule gives the service with its name.
	lists := func() []wire.Service {
		t.Helper()
		page, e := f.s.ListServices(f.ctx, f.member, f.teamScope, machineservices.ServiceQuery{Limit: 50, Q: "nas"})
		if e != nil || page.Total != len(page.Items) {
			t.Fatalf("list %+v %v", page, e)
		}
		return page.Items
	}
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	// Nor does a refused name tell them of it.
	nasTaken := func() string {
		return machinealias.Describe(f.ctx, f.store.SQL(), f.member, second, sql.NullString{}, &machinealias.TakenError{Name: "nas", Workspace: "team:" + f.team}).Error()
	}
	if e := nasTaken(); e != "This name is already used in this workspace. Choose another name." {
		t.Errorf("a member who may not see nas is told %q", e)
	}
	if got, listed := f.item(f.member); len(lists()) != 0 || listed && (len(got.LANServices) != 0 || got.BlockedServices != nil || got.TopLevelNames != nil) {
		t.Errorf("a member without access: %+v %+v", lists(), got)
	}
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,0,false,'account',$2,'service',$3,'private_access',int4range(22,23) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, nas.ID)
	if e := nasTaken(); e != "A service named nas already exists. Choose another name." {
		t.Errorf("a member who reaches nas is told %q", e)
	}
	if got, _ := f.item(f.member); len(got.LANServices) != 1 || !slices.Equal(got.LANServices[0].Names, []string{"nas", "nas.office"}) {
		t.Errorf("a member with a rule: %+v", got)
	}
	if got := lists(); len(got) != 1 || got[0].CanManage {
		t.Errorf("a member with a rule lists %+v", got)
	}
	for what, e := range map[string]error{
		"rename": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, nas.ID, wire.ServiceChange{Name: "x"})
			return e
		}(),
		"ports": func() error {
			_, e := f.s.ChangeService(f.ctx, f.member, f.teamScope, nas.ID, wire.ServiceChange{AddPorts: []string{"80"}})
			return e
		}(),
		"unpublish": f.s.UnpublishService(f.ctx, f.member, f.teamScope, nas.ID),
	} {
		if !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("%s by a member: %v", what, e)
		}
	}
	// Its other name keeps the service, its address and its rules.
	long, e := f.publish(f.owner, f.teamScope, with(func(in *wire.ServicePublish) { in.Scope = wire.ScopeMachine }))
	if e != nil || long.ID != nas.ID || long.Address != nas.Address || long.FQDN != "nas.office.local.example.test" {
		t.Errorf("under its machine: %+v %v", long, e)
	}
	if again, e := f.publish(f.owner, f.teamScope, host); e != nil || again.Scope != wire.ScopeMachine {
		t.Errorf("published again without a choice: %+v %v", again, e)
	}
	if short, e := f.publish(f.owner, f.teamScope, with(func(in *wire.ServicePublish) { in.Scope = wire.ScopeTopLevel })); e != nil || short.ID != nas.ID || short.FQDN != nas.FQDN {
		t.Errorf("back to the short name: %+v %v", short, e)
	}
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_id=$2`, f.team, f.machine)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	if got := f.get(nas.ID); got.Scope != wire.ScopeMachine || got.FQDN != "nas.office.local.example.test" {
		t.Errorf("after its machine left the team: %+v", got)
	}
}

// A team member lists every service of a machine they may use, and of one they may not only the service a rule gives them.
func TestServiceListShowsAMemberOnlyWhatConcernsThemOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	var nas wire.Service
	for _, in := range []wire.ServicePublish{{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine},
		{Kind: wire.KindHost, Name: "print", Target: "192.168.1.11", Ports: "80", MachineID: f.machine}, {Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine}} {
		out, e := f.publish(f.owner, f.teamScope, in)
		if e != nil {
			t.Fatal(e)
		}
		if in.Name == "nas" {
			nas = out
		}
	}
	names := func(actor string) (out []string) {
		t.Helper()
		page, e := f.s.ListServices(f.ctx, actor, f.teamScope, machineservices.ServiceQuery{Limit: 50})
		if e != nil || page.Total != len(page.Items) {
			t.Fatalf("list %+v %v", page, e)
		}
		for _, s := range page.Items {
			out = append(out, s.Name)
		}
		return out
	}
	allow := func(rule int, kind, target, action string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,$2,false,'account',$3,$4,$5,$6,int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, rule, f.member, kind, target, action)
	}
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	if got := names(f.owner); !reflect.DeepEqual(got, []string{"app", "nas", "print"}) {
		t.Fatalf("the owner lists %v", got)
	}
	if got := names(f.member); got != nil {
		t.Fatalf("a member without a rule lists %v", got)
	}
	allow(0, "service", nas.ID, "private_access")
	if got := names(f.member); !reflect.DeepEqual(got, []string{"nas"}) {
		t.Fatalf("a member allowed one service lists %v", got)
	}
	// Another use of the machine tells nothing of the services they cannot reach, nor does a workspace name whose port
	// they reach nowhere.
	allow(1, "machine", f.machine, "exec")
	if _, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindPort, Name: "every", Port: 9090, Scope: wire.ScopeAllMachines}); e != nil {
		t.Fatal(e)
	}
	if got := names(f.member); !reflect.DeepEqual(got, []string{"nas"}) {
		t.Fatalf("a member who may run commands on the machine lists %v", got)
	}
	allow(2, "machine", f.machine, "private_access")
	if got := names(f.member); !slices.Contains(got, "app") || !slices.Contains(got, "every") || slices.Contains(got, "print") {
		t.Fatalf("a member with private access to every port lists %v", got)
	}
}

// A team's workspace names follow the team as its other settings do: nobody lists or changes them while it is suspended, nor
// an admin whose SSO sign-in is due.
func TestServicesNeedAWorkingTeamAndItsSSOSignInOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, f.team, f.member)
	in := wire.ServicePublish{Kind: wire.KindPort, Scope: wire.ScopeAllMachines, Name: "every", Port: 9090}
	made, e := f.publish(f.member, f.teamScope, in)
	if e != nil {
		t.Fatalf("an admin publishes a team name: %v", e)
	}
	refused := func(why, actor string, want error) {
		t.Helper()
		_, lists := f.s.ListServices(f.ctx, actor, f.teamScope, machineservices.ServiceQuery{Limit: 50})
		_, publishes := f.publish(actor, f.teamScope, in)
		_, renames := f.s.ChangeService(f.ctx, actor, f.teamScope, made.ID, wire.ServiceChange{Name: "other"})
		_, hosts := f.s.SubnetHosts(f.ctx, actor, f.teamScope, made.ID, "", 50, 0)
		_, addsHost := f.s.AddSubnetHost(f.ctx, actor, f.teamScope, made.ID, "10.0.0.30")
		for what, e := range map[string]error{"list": lists, "publish": publishes, "rename": renames, "hosts": hosts, "add a host": addsHost,
			"wake": f.s.WakeService(f.ctx, actor, f.teamScope, made.ID), "unpublish": f.s.UnpublishService(f.ctx, actor, f.teamScope, made.ID)} {
			if !errors.Is(e, want) {
				t.Errorf("%s, %s: %v, want %v", why, what, e, want)
			}
		}
	}
	f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.team)
	refused("SSO sign-in due", f.member, teams.ErrSSORequired)
	f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, f.team, f.member)
	if _, e = f.publish(f.member, f.teamScope, in); e != nil {
		t.Errorf("after the SSO sign-in: %v", e)
	}
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	refused("suspended team's owner", f.owner, workspace.ErrForbidden)
	refused("suspended team's admin", f.member, workspace.ErrForbidden)
}

// The owner and admins of a suspended team manage nothing on its machines, also when no team is selected.
func TestASuspendedTeamManagesNoMachineOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, f.team, f.member)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	app := wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine}
	desk := wire.FrontDesk{Port: 443, Scheme: "https"}
	works := func(when string) {
		t.Helper()
		for _, actor := range []string{f.owner, f.member} {
			if _, e := f.publish(actor, f.teamScope, app); e != nil {
				t.Errorf("%s, publish: %v", when, e)
			}
			if e := f.s.SetFrontDesk(f.ctx, actor, f.teamScope, f.machine, desk); e != nil {
				t.Errorf("%s, front desk: %v", when, e)
			}
		}
	}
	works("a working team")
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	added, moved := app, app
	added.Name, moved.Port = "new", 3000
	for _, actor := range []string{f.owner, f.member} {
		for what, in := range map[string]wire.ServicePublish{"a new service": added, "a service's update": moved} {
			if _, e := f.publish(actor, f.personal, in); !errors.Is(e, machineservices.ErrDenied) {
				t.Errorf("suspended, %s: %v", what, e)
			}
		}
		if e := f.s.SetFrontDesk(f.ctx, actor, f.personal, f.machine, desk); !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("suspended, front desk: %v", e)
		}
	}
	f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)
	works("the team works again")
}

// A right to a subnet tells nothing of a host in it that is published as its own service, until a rule gives that too.
func TestSubnetRightDoesNotDescribeAnotherServiceOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	publish := func(kind, name, target string) string {
		t.Helper()
		out, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: kind, Name: name, Target: target, MachineID: f.machine})
		if e != nil {
			t.Fatal(e)
		}
		return out.ID
	}
	nas, lab := publish(wire.KindHost, "nas", "10.0.0.5"), publish(wire.KindSubnet, "lab", "10.0.0.0/24")
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	for i, id := range []string{lab, nas} {
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,$2,false,'account',$3,'service',$4,'private_access',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, i, f.member, id)
		if _, e := f.s.AddSubnetHost(f.ctx, f.member, f.teamScope, lab, "10.0.0.30"); e != nil {
			t.Fatalf("a host of the allowed subnet: %v", e)
		}
		got, e := f.s.AddSubnetHost(f.ctx, f.member, f.teamScope, lab, "10.0.0.5")
		if id == lab && (!errors.Is(e, machineservices.ErrDenied) || got != (wire.SubnetHost{})) {
			t.Fatalf("another service, without a rule: %+v %v", got, e)
		}
		if id == nas && (e != nil || got.Name != "nas" || got.Address == "") {
			t.Fatalf("another service, with a rule: %+v %v", got, e)
		}
	}
}

// The viewer snapshot carries only host and subnet services the viewer may reach (their publisher, or whom a
// policy rule allows) and the exit node only to whom may use it; a machine with nothing for the viewer is not listed.
func TestServiceSnapshotFilterOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, f.team, f.machine, f.owner)
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", Ports: "443", MachineID: f.machine})
	got, ok := f.item(f.owner)
	if !ok || len(got.LANServices) != 2 || got.LANServices[0].Name != "lab" || !reflect.DeepEqual(got.LANServices[1], wire.LANService{ID: nas.ID, Name: "nas", Kind: wire.KindHost, Names: []string{"nas", "nas.office"}, Target: "192.168.1.10", Ports: "22", Address: "127.100.128.1", Workspace: "personal"}) || got.ExitNode {
		t.Fatalf("owner item %+v", got)
	}
	if got, ok := f.item(f.member); ok && len(got.LANServices) != 0 {
		t.Fatalf("member sees services it may not reach: %+v", got.LANServices)
	}
	// A service the member published (as if they managed the machine) is theirs to reach.
	f.exec(`INSERT INTO paperboat.machine_port_names(scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES('machine',$3,'mine',$1,$2,'host','192.168.1.50','80','127.100.192.9')`, f.machine, f.member, f.team)
	if got, ok := f.item(f.member); !ok || len(got.LANServices) != 1 || got.LANServices[0].Name != "mine" {
		t.Fatalf("member item %+v %v", got, ok)
	}
	// A service a rule denies is named as blocked to its publisher, so their computer can say why it does not open.
	nas, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target)
 SELECT id,0,true,'account',$2,'service',$3,'private_access',int4range(1,65536),$4,'host','192.168.1.10' FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, nas.ID, f.machine)
	if got, _ := f.item(f.member); got.BlockedServices != nil {
		t.Fatalf("a deny told the member of a service nothing gives them: %v", got.BlockedServices)
	}
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,1,false,'account',$2,'service',$3,'private_access',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, nas.ID)
	if got, _ := f.item(f.member); got.BlockedServices != nil || len(got.LANServices) != 1 {
		t.Fatalf("a deny named a service to a member who neither published it nor manages its machine: %+v", got)
	}
	f.exec(`UPDATE paperboat.machine_port_names SET created_by=$2 WHERE id=$1`, nas.ID, f.member)
	if got, _ := f.item(f.member); !reflect.DeepEqual(got.BlockedServices, []wire.BlockedService{{Name: "nas", Workspace: f.team}}) || len(got.LANServices) != 1 {
		t.Fatalf("blocked for its publisher: %+v", got)
	}
	if got, _ := f.item(f.owner); got.BlockedServices != nil {
		t.Fatalf("blocked for the owner: %v", got.BlockedServices)
	}
	f.exec(`DELETE FROM paperboat.workspace_policies WHERE team_id=$1`, f.team)
	if e := f.s.SetExitNode(f.ctx, f.member, f.personal, f.machine, true); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("exit node by a non-manager: %v", e)
	}
	if e := f.s.SetExitNode(f.ctx, f.owner, f.personal, f.machine, true); e != nil {
		t.Fatal(e)
	}
	if offered, e := f.s.ExitNodeOffered(f.ctx, f.owner, f.personal, f.machine); e != nil || !offered {
		t.Fatalf("offered %v %v", offered, e)
	}
	if got, _ := f.item(f.owner); !got.ExitNode {
		t.Fatal("owner does not see the offered exit node")
	}
	if got, _ := f.item(f.member); got.ExitNode {
		t.Fatal("member may use an exit node no policy allows")
	}
	if e := f.s.SetExitNode(f.ctx, f.owner, f.personal, f.machine, true); e != nil {
		t.Fatalf("offering again: %v", e)
	}

	// The offer is Personal's: a team has its own, and only where the machine is.
	if got, _ := f.item(f.owner); !reflect.DeepEqual(got.ExitWorkspaces, []string{"personal"}) {
		t.Fatalf("offered in %v, want Personal", got.ExitWorkspaces)
	}
	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1`, f.team)
	if e := f.s.SetExitNode(f.ctx, f.owner, f.teamScope, f.machine, true); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("offered in a team the machine is not in: %v", e)
	}
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT(team_id,resource_kind,resource_id) DO UPDATE SET active=true`, f.team, f.machine, f.owner)
	if offered, e := f.s.ExitNodeOffered(f.ctx, f.owner, f.teamScope, f.machine); e != nil || offered {
		t.Fatalf("a Personal offer shows in the team: %v %v", offered, e)
	}
	if e := f.s.SetExitNode(f.ctx, f.owner, f.teamScope, f.machine, true); e != nil {
		t.Fatal(e)
	}
	if got, _ := f.item(f.owner); !reflect.DeepEqual(got.ExitWorkspaces, []string{"personal", f.team}) {
		t.Fatalf("offered in %v, want both", got.ExitWorkspaces)
	}
	// No workspace selected is the one the machine lives in.
	if e := f.s.SetExitNode(f.ctx, f.owner, workspace.Scope{}, f.machine, false); e != nil {
		t.Fatal(e)
	}
	if got, _ := f.item(f.owner); !reflect.DeepEqual(got.ExitWorkspaces, []string{f.team}) {
		t.Fatalf("offered in %v, want the team alone", got.ExitWorkspaces)
	}
}

// Within 30 s a scan does not answer a request for more than it did, nor one after it failed: those are refused.
func TestDiscoveryAgainTooSoonIsRefusedOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	if e := f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); e != nil {
		t.Fatal(e)
	}
	if e := f.s.RequestDiscovery(f.ctx, f.owner, f.machine, true); !errors.Is(e, machineservices.ErrDiscoveryBusy) {
		t.Fatalf("a warm scan after one without: %v", e)
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || requests.Discovery == nil {
		t.Fatalf("requests %+v %v", requests, e)
	}
	if e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Error: "no network interface"}); e != nil {
		t.Fatal(e)
	}
	if e = f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); !errors.Is(e, machineservices.ErrDiscoveryBusy) {
		t.Fatalf("a scan after a failed one: %v", e)
	}
}

// Discovery runs on demand for managers of an online machine, at most every 30 s (a scan that recent answers a request for
// no more than it did, such as pb discover right after publishing a subnet); the machine fetches the request,
// reports neighbours for exactly that request, and a host published at a discovered address gets its MAC (wake) and
// mDNS ports. Wake requests are handed over once.
func TestDiscoveryAndWakeOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	if d, e := f.s.Discovered(f.ctx, f.owner, f.personal, f.machine); e != nil || d.State != wire.DiscoveryIdle || d.Items == nil {
		t.Fatalf("before any scan %+v %v", d, e)
	}
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	if e := f.s.WakeService(f.ctx, f.owner, f.personal, nas.ID); !errors.Is(e, machineservices.ErrNoMAC) {
		t.Fatalf("wake without a MAC: %v", e)
	}
	if e := f.s.RequestDiscovery(f.ctx, f.member, f.machine, false); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("discovery by a non-manager: %v", e)
	}
	if _, e := f.s.Discovered(f.ctx, f.member, f.personal, f.machine); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("discovered by a non-manager: %v", e)
	}
	if e := f.s.RequestDiscovery(f.ctx, f.owner, f.machine, true); e != nil {
		t.Fatal(e)
	}
	first, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || first.Discovery == nil {
		t.Fatalf("requests %+v %v", first, e)
	}
	// Within 30 s the running scan answers whoever asks for no more than it does, and starts no second one.
	for _, warm := range []bool{false, true} {
		if e := f.s.RequestDiscovery(f.ctx, f.owner, f.machine, warm); e != nil {
			t.Fatalf("second discovery within 30 s, warm %v: %v", warm, e)
		}
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || requests.Discovery == nil || !requests.Discovery.Warm || !requests.Discovery.RequestedAt.Equal(first.Discovery.RequestedAt) {
		t.Fatalf("requests %+v %v", requests, e)
	}
	now := time.Now().UTC()
	report := wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Items: []wire.Neighbor{
		{IP: "192.168.1.10", MAC: "aa:bb:cc:dd:ee:01", Names: []string{"nas"}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now},
		{IP: "192.168.1.20", MAC: "aa:bb:cc:dd:ee:02", Names: []string{"Camera"}, Sources: []string{"arp", "mdns"}, MDNSServices: []wire.MDNSService{{Type: "_http._tcp", Port: 8081}, {Type: "_sip._udp", Port: 5060}}, LastSeen: now},
	}}
	stale := report
	stale.RequestedAt = stale.RequestedAt.Add(-time.Minute)
	if e = f.s.RecordDiscovery(f.ctx, f.machine, stale); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("result for another request: %v", e)
	}
	if e = f.s.RecordDiscovery(f.ctx, f.machine, report); e != nil {
		t.Fatal(e)
	}
	if e = f.s.RecordDiscovery(f.ctx, f.machine, report); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("second result for one request: %v", e)
	}
	d, e := f.s.Discovered(f.ctx, f.owner, f.personal, f.machine)
	if e != nil || d.State != wire.DiscoveryDone || !d.Warm || d.FinishedAt == nil || len(d.Items) != 2 || d.Items[0].PublishedServiceID != nas.ID || d.Items[1].PublishedServiceID != "" || d.Items[0].Name != nas.Name || d.Items[1].Name != "Camera" {
		t.Fatalf("discovered %+v %v", d, e)
	}
	cam := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "camera", Target: "192.168.1.20", MachineID: f.machine})
	if cam.MAC != "aa:bb:cc:dd:ee:02" || cam.Ports != "8081,5060/udp" {
		t.Fatalf("camera %+v", cam)
	}
	if e = f.s.WakeService(f.ctx, f.member, f.personal, cam.ID); !errors.Is(e, machineservices.ErrServiceNotFound) {
		t.Fatalf("wake from another workspace: %v", e)
	}
	if e = f.s.WakeService(f.ctx, f.owner, f.personal, cam.ID); e != nil {
		t.Fatal(e)
	}
	if e = f.s.WakeService(f.ctx, f.owner, f.personal, cam.ID); e != nil {
		t.Fatalf("waking twice: %v", e)
	}
	requests, e = f.s.LANRequests(f.ctx, f.machine)
	if e != nil || requests.Discovery != nil || len(requests.Wakes) != 1 {
		t.Fatalf("wake requests %+v %v", requests, e)
	}
	woken := requests.Wakes[0]
	if woken.ServiceID != cam.ID || woken.MAC != "aa:bb:cc:dd:ee:02" || woken.Target != "192.168.1.20" || !reflect.DeepEqual(woken.Ports, []int{8081}) {
		t.Fatalf("wake request %+v", woken)
	}
	if w := f.get(cam.ID).Wake; w == nil || w.State != wire.WakeWaiting || !w.RequestedAt.Equal(woken.RequestedAt) {
		t.Fatalf("waking %+v", w)
	}
	outcome := wire.WakeReport{ServiceID: cam.ID, RequestedAt: woken.RequestedAt, Answered: true}
	if e = f.s.RecordWake(f.ctx, f.machine+"-other", outcome); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("wake result from another machine: %v", e)
	}
	if e = f.s.RecordWake(f.ctx, f.machine, outcome); e != nil {
		t.Fatal(e)
	}
	if w := f.get(cam.ID).Wake; w == nil || w.State != wire.WakeOn {
		t.Fatalf("woken %+v", w)
	}
	if requests, e = f.s.LANRequests(f.ctx, f.machine); e != nil || len(requests.Wakes) != 0 {
		t.Fatalf("wake handed over twice: %+v %v", requests, e)
	}
	// A host published while its device was off has no MAC: the publishing machine is asked for it, and only its
	// answer for that target is stored, once. A later scan that sees the address teaches it too.
	box := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "box", Target: "192.168.1.30", Ports: "22", MachineID: f.machine})
	tv := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "tv", Target: "192.168.1.31", Ports: "22", MachineID: f.machine})
	requests, e = f.s.LANRequests(f.ctx, f.machine)
	if e != nil || len(requests.MACs) != 2 {
		t.Fatalf("unknown MACs %+v %v", requests, e)
	}
	learned := wire.LearnedMAC{ServiceID: box.ID, Target: "192.168.1.30", MAC: "aa:bb:cc:dd:ee:30"}
	if e = f.s.RecordMAC(f.ctx, f.machine+"-other", learned); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("MAC from another machine: %v", e)
	}
	wrong := learned
	wrong.Target = "192.168.1.31"
	if e = f.s.RecordMAC(f.ctx, f.machine, wrong); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("MAC for another address: %v", e)
	}
	for _, mac := range []string{learned.MAC, "aa:bb:cc:dd:ee:99"} {
		learned.MAC = mac
		if e = f.s.RecordMAC(f.ctx, f.machine, learned); e != nil {
			t.Fatal(e)
		}
	}
	if got := f.get(box.ID).MAC; got != "aa:bb:cc:dd:ee:30" {
		t.Fatalf("learned MAC %q", got)
	}
	f.exec(`UPDATE paperboat.machine_lan_discoveries SET requested_at=now()-interval '1 minute' WHERE machine_id=$1`, f.machine)
	if e = f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); e != nil {
		t.Fatal(e)
	}
	requests, _ = f.s.LANRequests(f.ctx, f.machine)
	if e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Items: []wire.Neighbor{
		{IP: "192.168.1.31", MAC: "aa:bb:cc:dd:ee:31", Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now},
	}}); e != nil {
		t.Fatal(e)
	}
	if got := f.get(tv.ID).MAC; got != "aa:bb:cc:dd:ee:31" {
		t.Fatalf("scanned MAC %q", got)
	}
	// A failed scan keeps no neighbours; an offline machine is not asked.
	f.exec(`UPDATE paperboat.machine_lan_discoveries SET requested_at=now()-interval '1 minute' WHERE machine_id=$1`, f.machine)
	if e = f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); e != nil {
		t.Fatal(e)
	}
	requests, _ = f.s.LANRequests(f.ctx, f.machine)
	if e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Error: "no neighbour table"}); e != nil {
		t.Fatal(e)
	}
	if d, e = f.s.Discovered(f.ctx, f.owner, f.personal, f.machine); e != nil || d.State != wire.DiscoveryFailed || d.Error != "no neighbour table" || len(d.Items) != 0 {
		t.Fatalf("failed scan %+v %v", d, e)
	}
	f.exec(`UPDATE paperboat.machine_lan_discoveries SET requested_at=now()-interval '1 minute' WHERE machine_id=$1`, f.machine)
	f.exec(`UPDATE paperboat.user_machines SET online=false WHERE id=$1`, f.machine)
	if e = f.s.RequestDiscovery(f.ctx, f.owner, f.machine, false); !errors.Is(e, machineservices.ErrMachineOffline) {
		t.Fatalf("offline machine: %v", e)
	}
	if e = f.s.WakeService(f.ctx, f.owner, f.personal, nas.ID); !errors.Is(e, machineservices.ErrMachineOffline) {
		t.Fatalf("wake through an offline machine: %v", e)
	}
}

// A published subnet gives its hosts client addresses one by one: those a scan found, one added by hand and one used for
// the first time, never the rest of the range. Each gets its ports from the machine's check, whoever may reach the subnet
// sees them, and unpublishing takes them all away.
func TestSubnetHostsOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, f.team, f.machine, f.owner)
	f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "nas", Target: "10.0.0.5", MachineID: f.machine})
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	hosts := func() map[string]wire.SubnetHost {
		t.Helper()
		out := map[string]wire.SubnetHost{}
		item, _ := f.item(f.owner)
		for _, l := range item.LANServices {
			for _, h := range l.Hosts {
				out[h.IP] = h
			}
		}
		return out
	}
	if got := hosts(); len(got) != 0 {
		t.Fatalf("a published range took addresses by itself: %+v", got)
	}
	requests, e := f.s.LANRequests(f.ctx, f.machine)
	if e != nil || requests.Discovery == nil || !requests.Discovery.Warm {
		t.Fatalf("publishing a subnet must ask for a scan: %+v %v", requests, e)
	}
	now := time.Now().UTC()
	if e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Items: []wire.Neighbor{
		{IP: "10.0.0.5", Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now}, // its own service already
		{IP: "10.0.0.20", MAC: "aa:bb:cc:dd:ee:20", Names: []string{"camera"}, Sources: []string{"arp", "mdns"}, MDNSServices: []wire.MDNSService{{Type: "_http._tcp", Port: 8081}}, LastSeen: now},
		{IP: "192.168.9.9", Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now}, // outside the range
	}}); e != nil {
		t.Fatal(e)
	}
	got := hosts()
	if want := (wire.SubnetHost{IP: "10.0.0.20", Address: "127.100.128.2", Ports: "8081", Name: "camera", PortsChecking: true}); len(got) != 1 || got["10.0.0.20"] != want {
		t.Fatalf("after the scan %+v, want %+v", got, want)
	}
	requests, e = f.s.LANRequests(f.ctx, f.machine)
	if e != nil || len(requests.Probes) != 2 || requests.Probes[0].Target != "10.0.0.5" || requests.Probes[1].Target != "10.0.0.20" || requests.Probes[1].ServiceID != lab.ID {
		t.Fatalf("probes %+v %v", requests, e)
	}
	probe := wire.ProbeReport{ServiceID: lab.ID, Target: "10.0.0.21", RequestedAt: requests.Probes[1].RequestedAt, OpenPorts: []int{22}, OpenUDPPorts: []int{53}}
	if e = f.s.RecordProbe(f.ctx, f.machine, probe); !errors.Is(e, machineservices.ErrNotRequested) {
		t.Fatalf("probe of a host nobody asked about: %v", e)
	}
	probe.Target = "10.0.0.20"
	if e = f.s.RecordProbe(f.ctx, f.machine, probe); e != nil {
		t.Fatal(e)
	}
	if h := hosts()["10.0.0.20"]; h.Ports != "22,8081,53/udp" || h.PortsChecking {
		t.Fatalf("after the check %+v", h)
	}
	added, e := f.s.AddSubnetHost(f.ctx, f.owner, f.personal, lab.ID, "10.0.0.30")
	if e != nil || added.Address != "127.100.128.3" || !added.PortsChecking {
		t.Fatalf("add %+v %v", added, e)
	}
	if again, e := f.s.AddSubnetHost(f.ctx, f.owner, f.personal, lab.ID, "10.0.0.30"); e != nil || again.Address != added.Address {
		t.Fatalf("adding again %+v %v", again, e)
	}
	if own, e := f.s.AddSubnetHost(f.ctx, f.owner, f.personal, lab.ID, "10.0.0.5"); e != nil || own.Address != "127.100.128.1" {
		t.Fatalf("a host with its own service keeps that address: %+v %v", own, e)
	}
	for ip, want := range map[string]error{"10.0.1.1": machineservices.ErrNotInSubnet, "127.0.0.1": wire.ErrTargetRefused, "169.254.169.254": wire.ErrTargetRefused, "nas": wire.ErrInvalid} {
		if _, e := f.s.AddSubnetHost(f.ctx, f.owner, f.personal, lab.ID, ip); !errors.Is(e, want) {
			t.Errorf("add %s: %v, want %v", ip, e, want)
		}
	}
	if _, e = f.s.AddSubnetHost(f.ctx, f.member, f.personal, lab.ID, "10.0.0.31"); !errors.Is(e, machineservices.ErrServiceNotFound) {
		t.Fatalf("add from another workspace: %v", e)
	}
	tx, e := f.store.SQL().BeginTx(f.ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback()
	for range 2 { // the second use of a host changes nothing
		if e = machineservices.UseSubnetHostTx(f.ctx, tx, f.machine, lab.ID, netip.MustParseAddr("10.0.0.40"), wire.TCP, 2222); e != nil {
			t.Fatal(e)
		}
	}
	if e = tx.Commit(); e != nil {
		t.Fatal(e)
	}
	if h := hosts()["10.0.0.40"]; h.Address != "127.100.128.4" || h.Ports != "2222" {
		t.Fatalf("first use %+v", h)
	}
	page, e := f.s.SubnetHosts(f.ctx, f.owner, f.personal, lab.ID, "camera", 10, 0)
	if e != nil || page.Total != 1 || page.Items[0].IP != "10.0.0.20" {
		t.Fatalf("list %+v %v", page, e)
	}
	// A complete scan that misses a device moves it last, with the time it was last seen; a published device of the
	// range is listed with its own name and address, to whom may see that service.
	f.exec(`UPDATE paperboat.machine_lan_discoveries SET state='pending',warm=true,requested_at=now() WHERE machine_id=$1`, f.machine)
	if requests, e = f.s.LANRequests(f.ctx, f.machine); e == nil {
		e = f.s.RecordDiscovery(f.ctx, f.machine, wire.DiscoveryReport{RequestedAt: requests.Discovery.RequestedAt, Items: []wire.Neighbor{
			{IP: "10.0.0.30", Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: now}}})
	}
	if e != nil {
		t.Fatal(e)
	}
	if page, e = f.s.SubnetHosts(f.ctx, f.owner, f.personal, lab.ID, "", 10, 0); e != nil || page.Total != 4 {
		t.Fatalf("list after the second scan %+v %v", page, e)
	}
	nas, found, missed := page.Items[0], page.Items[1], page.Items[3]
	if found.IP != "10.0.0.30" || found.LastSeen != nil || nas.Name != "nas" || nas.ServiceID == "" || nas.Address != "127.100.128.1" ||
		missed.IP != "10.0.0.20" || missed.LastSeen == nil || missed.Address != "127.100.128.2" {
		t.Fatalf("list after the second scan %+v", page.Items)
	}
	var shown int
	if e = f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*) FROM paperboat.subnet_devices($1,$2,true,false,NULL) WHERE service_id<>''`, lab.ID, f.member).Scan(&shown); e != nil || shown != 0 {
		t.Fatalf("a member who may not see the published device gets %d, %v", shown, e)
	}
	if got := f.get(lab.ID); got.HostCount != 4 {
		t.Fatalf("host count %+v", got)
	}
	if item, ok := f.item(f.member); ok && len(item.LANServices) != 0 {
		t.Fatalf("a team member sees a subnet no rule allows: %+v", item.LANServices)
	}
	// The bound: using or adding a host never replaces one of a full subnet; a scan replaces the host not seen for longest,
	// and the new host does not take over its address.
	f.exec(`UPDATE paperboat.machine_subnet_hosts SET last_seen=now()-interval '1 day' WHERE ip='10.0.0.30'`)
	for _, evict := range []bool{false, true} {
		f.exec(`SELECT paperboat.add_subnet_hosts($1,'[{"ip":"10.0.0.50","ports":"","name":""}]'::jsonb,3,$2)`, lab.ID, evict)
		if got := hosts(); len(got) != 3 || (got["10.0.0.30"].IP == "") != evict || (got["10.0.0.50"].Address == "127.100.128.5") != evict {
			t.Fatalf("full subnet, evict %v: %+v", evict, got)
		}
	}
	// A machine that moves to a team takes that team's addresses.
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	var moved, distinct int
	if e = f.store.SQL().QueryRowContext(f.ctx, `SELECT count(*),count(DISTINCT a) FROM (SELECT address AS a FROM paperboat.machine_port_names WHERE machine_id=$1 AND kind='host'
 UNION ALL SELECT address FROM paperboat.machine_subnet_hosts WHERE service_id=$2) x WHERE a>=inet '127.100.192.0'`, f.machine, lab.ID).Scan(&moved, &distinct); e != nil || moved != 4 || distinct != 4 {
		t.Fatalf("after the move %d addresses, %d distinct: %v", moved, distinct, e)
	}
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, f.machine)
	if tx, e = f.store.SQL().BeginTx(f.ctx, nil); e == nil {
		e = errors.Join(machineservices.UseSubnetHostTx(f.ctx, tx, f.machine, lab.ID, netip.MustParseAddr("10.0.0.41"), wire.UDP, 27015), tx.Commit())
	}
	if h := hosts()["10.0.0.41"]; e != nil || h.Ports != "27015/udp" {
		t.Fatalf("first use over udp %+v %v", h, e)
	}
	if e = f.s.UnpublishService(f.ctx, f.owner, f.personal, lab.ID); e != nil {
		t.Fatal(e)
	}
	if got := hosts(); len(got) != 0 {
		t.Fatalf("hosts left after unpublish: %+v", got)
	}
}

// The workspace owner does not reach a member's published host by owning the workspace: only its publisher does until a
// rule allows others.
func TestOnlyThePublisherReachesANewServiceOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, f.team, f.machine, f.owner)
	f.exec(`INSERT INTO paperboat.machine_port_names(scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES('machine',$3,'theirs',$1,$2,'host','192.168.1.50','80','127.100.192.9')`, f.machine, f.member, f.team)
	for actor, want := range map[string]int{f.owner: 0, f.member: 1} {
		if item, _ := f.item(actor); len(item.LANServices) != want {
			t.Errorf("%s sees %d services, want %d", actor, len(item.LANServices), want)
		}
	}
}

// A publish that started before another one gave an address out must not give out the same one: it retries.
func TestConcurrentPublishesTakeDifferentAddressesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	lab := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	first, e := f.store.SQL().BeginTx(f.ctx, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer first.Rollback()
	if e = machineservices.UseSubnetHostTx(f.ctx, first, f.machine, lab.ID, netip.MustParseAddr("10.0.0.40"), wire.TCP, 22); e != nil {
		t.Fatal(e)
	}
	published := make(chan wire.Service, 1)
	failed := make(chan error, 1)
	go func() {
		service, e := f.s.PublishService(f.ctx, f.owner, f.personal, wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeMachine, Name: "nas", Target: "10.0.0.5", MachineID: f.machine})
		published <- service
		failed <- e
	}()
	time.Sleep(300 * time.Millisecond) // the publish has its snapshot and waits for the first transaction
	if e = first.Commit(); e != nil {
		t.Fatal(e)
	}
	service, e := <-published, <-failed
	if e != nil || service.Address != "127.100.128.2" {
		t.Fatalf("concurrent publish got %q (%v), want the next address", service.Address, e)
	}
}

// Who may reach some addresses of a subnet sees the subnet with the devices there, whichever they are now, and is told
// nothing of the others.
func TestASubnetListsOnlyReachedAddressesOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	lab, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	rule := func(deny bool, within string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_range)
 SELECT p.id,0,$2,'account',$3,'service',n.id,'private_access',int4range(1,65536),n.machine_id,n.kind,n.target,nullif($5,'') FROM paperboat.workspace_policies p, paperboat.machine_port_names n WHERE p.team_id=$1 AND n.id=$4`, f.team, deny, f.member, lab.ID, within)
	}
	sees := func(when string, devices string, pairs ...string) {
		t.Helper()
		var items []wire.Neighbor
		for i := 0; i < len(pairs); i += 2 {
			items = append(items, wire.Neighbor{IP: pairs[i], MAC: pairs[i+1], Names: []string{}, Sources: []string{"arp"}, MDNSServices: []wire.MDNSService{}, LastSeen: time.Now().UTC()})
		}
		if len(items) > 0 {
			if _, e := f.s.RecordSighting(f.ctx, f.machine, wire.Sighting{Items: items, Follow: true}); e != nil {
				t.Fatal(e)
			}
		}
		page, e := f.s.SubnetHosts(f.ctx, f.member, f.teamScope, lab.ID, "", 50, 0)
		if e != nil || page.Total != len(page.Items) {
			t.Fatalf("%s: %+v %v", when, page, e)
		}
		var listed, snapshot []string
		for _, h := range page.Items {
			listed = append(listed, h.IP)
		}
		item, _ := f.item(f.member)
		if len(item.LANServices) != 1 {
			t.Fatalf("%s: the subnet is not shown: %+v", when, item)
		}
		for _, h := range item.LANServices[0].Hosts {
			snapshot = append(snapshot, h.IP)
		}
		services, e := f.s.ListServices(f.ctx, f.member, f.teamScope, machineservices.ServiceQuery{Limit: 50})
		if e != nil || len(services.Items) != 1 || services.Items[0].HostCount != len(listed) {
			t.Errorf("%s: %+v %v, want %d devices", when, services.Items, e, len(listed))
		}
		if got := strings.Join(listed, " "); got != devices || strings.Join(snapshot, " ") != devices {
			t.Errorf("%s: listed %v, in the snapshot %v, want %s", when, listed, snapshot, devices)
		}
	}
	const cam, nas = "3c:5a:b4:00:00:01", "3c:5a:b4:00:00:02"
	rule(false, "10.0.0.5")
	sees("one address allowed", "10.0.0.5", "10.0.0.5", cam, "10.0.0.6", nas)
	if got, e := f.s.AddSubnetHost(f.ctx, f.member, f.teamScope, lab.ID, "10.0.0.6"); !errors.Is(e, machineservices.ErrDenied) || got != (wire.SubnetHost{}) {
		t.Errorf("another address was told: %+v %v", got, e)
	}
	if _, e := f.s.AddSubnetHost(f.ctx, f.member, f.teamScope, lab.ID, "10.0.0.5"); e != nil {
		t.Errorf("the allowed address: %v", e)
	}
	if page, e := f.s.SubnetHosts(f.ctx, f.owner, f.teamScope, lab.ID, "", 50, 0); e != nil || page.Total != 2 {
		t.Errorf("who manages the machine sees all: %+v %v", page, e)
	}
	f.exec(`DELETE FROM paperboat.workspace_policy_rules WHERE subject_id=$1`, f.member)
	rule(false, "")
	rule(true, "10.0.0.8/30")
	sees("a range denied", "10.0.0.5 10.0.0.6")
	sees("a device moved into it", "10.0.0.6", "10.0.0.9", cam, "10.0.0.6", nas)
	sees("and out again", "10.0.0.6 10.0.0.20", "10.0.0.20", cam, "10.0.0.6", nas)
	// A deny on a Device that was there, which names no address of the subnet itself.
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target)
 SELECT id,1,true,'account',$2,'service','pn_gone','private_access',int4range(1,65536),$3,'host','10.0.0.6' FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, f.machine)
	sees("a Device denied", "10.0.0.20")
}

// Asking for a check of a device, or for its address, needs the right to its own IP: by a rule, and by the scope of the
// API token that asks, also when its creator manages the machine.
func TestASubnetsDeviceNeedsItsOwnAddressAllowedOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true) ON CONFLICT DO NOTHING`, f.team, f.machine, f.owner)
	lab, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindSubnet, Name: "lab", Target: "10.0.0.0/24", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	for _, ip := range []string{"10.0.0.5", "10.0.0.6"} {
		if _, e := f.s.AddSubnetHost(f.ctx, f.owner, f.teamScope, lab.ID, ip); e != nil {
			t.Fatal(e)
		}
	}
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_range)
 SELECT id,0,false,'account',$2,'service',$3,'private_access',int4range(1,65536),$4,'subnet','10.0.0.0/24','10.0.0.5' FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, lab.ID, f.machine)
	token := "tok_" + f.machine
	f.exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES($1,$2,$3,'ci',sha256(convert_to($1::text,'UTF8')),'[{"dst":["service:*"],"allow":["private_access"]}]',now()+interval '1 day')`, token, f.owner, f.team)
	f.exec(`INSERT INTO paperboat.api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports,service_range) VALUES($1,0,'service',$2,'private_access','[1,65535]','10.0.0.5')`, token, lab.ID)
	for name, by := range map[string]struct {
		ctx   context.Context
		actor string
	}{"a rule on one IP": {f.ctx, f.member}, "a manager's token for one IP": {auth.WithScopedToken(f.ctx, token), f.owner}} {
		f.exec(`UPDATE paperboat.machine_subnet_hosts SET ports_full_requested_at=NULL,ports_full_at=NULL WHERE service_id=$1`, lab.ID)
		if e := f.s.RequestPortCheck(by.ctx, by.actor, f.teamScope, lab.ID, "10.0.0.6"); !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("%s: a check of another device: %v", name, e)
		}
		if e := f.s.RequestPortCheck(by.ctx, by.actor, f.teamScope, lab.ID, "10.0.0.99"); !errors.Is(e, machineservices.ErrDenied) {
			t.Errorf("%s: tells which addresses have a device: %v", name, e)
		}
		if e := f.s.RequestPortCheck(by.ctx, by.actor, f.teamScope, lab.ID, "10.0.0.5"); e != nil {
			t.Errorf("%s: a check of its own device: %v", name, e)
		}
		if got, e := f.s.AddSubnetHost(by.ctx, by.actor, f.teamScope, lab.ID, "10.0.0.6"); !errors.Is(e, machineservices.ErrDenied) || got != (wire.SubnetHost{}) {
			t.Errorf("%s: another device's address: %+v %v", name, got, e)
		}
		if got, e := f.s.AddSubnetHost(by.ctx, by.actor, f.teamScope, lab.ID, "10.0.0.5"); e != nil || got.IP != "10.0.0.5" {
			t.Errorf("%s: its own device's address: %+v %v", name, got, e)
		}
		if page, e := f.s.ListServices(by.ctx, by.actor, f.teamScope, machineservices.ServiceQuery{Limit: 50}); e != nil || len(page.Items) != 1 || page.Items[0].HostCount != 1 {
			t.Errorf("%s: %+v %v, want one device counted", name, page.Items, e)
		}
	}
}

// One list of short names per workspace: the database refuses a machine the name of a service and a service that of a
// machine, whichever comes first and also when both come at once.
func TestAMachineAndAServiceNeverShareAShortNameOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	second := f.machine + "-2"
	f.addMachine(second, "lab")
	rename := func(name string) error {
		_, e := f.store.SQL().ExecContext(f.ctx, `UPDATE paperboat.user_machines SET alias=$2 WHERE id=$1`, second, name)
		if taken := machinealias.Taken(e, machineservices.ErrNameIsMachine, name); taken != nil {
			return machinealias.Describe(f.ctx, f.store.SQL(), f.owner, second, sql.NullString{}, taken)
		}
		return e
	}
	orange := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "orange", Target: "192.168.1.10", MachineID: f.machine})
	under := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeMachine, Name: "blue", Target: "192.168.1.11", MachineID: f.machine})
	var by *machinealias.TakenError
	if e := rename("orange"); !errors.As(e, &by) || by.By != machinealias.Service {
		t.Fatalf("a machine took a service's name: %v", e)
	}
	if e := rename("office"); !errors.As(e, &by) || by.By != machinealias.Machine {
		t.Fatalf("a machine took another's name: %v", e)
	}
	if e := rename("blue"); e != nil { // blue.office is another name than blue
		t.Fatal(e)
	}
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, orange.ID, wire.ServiceChange{Name: "blue"}); !errors.Is(e, machineservices.ErrNameIsMachine) || e.Error() != "A machine named blue already exists. Choose another name." {
		t.Fatalf("a service took a machine's name: %v", e)
	}
	in := wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeTopLevel, Name: "blue", Target: under.Target, MachineID: f.machine}
	if _, e := f.publish(f.owner, f.personal, in); !errors.Is(e, machineservices.ErrNameIsMachine) {
		t.Fatalf("a service's short name is a machine's: %v", e)
	}
	if e := rename("lab"); e != nil { // and the name is free again
		t.Fatal(e)
	}
	if got, e := f.publish(f.owner, f.personal, in); e != nil || !slices.Equal(got.Names, []string{"blue", "blue.office"}) {
		t.Fatalf("blue %+v %v", got, e)
	}
	if e := f.s.UnpublishService(f.ctx, f.owner, f.personal, orange.ID); e != nil {
		t.Fatal(e)
	}
	for round := range 5 {
		name := fmt.Sprintf("race-%d", round)
		published, renamed := make(chan error, 1), make(chan error, 1)
		go func() {
			_, e := f.publish(f.owner, f.personal, wire.ServicePublish{Kind: wire.KindHost, Scope: wire.ScopeTopLevel, Name: name, Target: "192.168.1.20", MachineID: f.machine})
			published <- e
		}()
		go func() { renamed <- rename(name) }()
		if first, other := <-published, <-renamed; (first == nil) == (other == nil) {
			t.Fatalf("%s: the service got %v and the machine %v, want exactly one of them named", name, first, other)
		}
	}
}

// An app on another device is one port of a published host, or of a device in a published network, of the same machine: named
// under that host, its own service for the rules, and gone with what it stands on.
func TestAnAppOnAnotherDeviceOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	second := f.machine + "-2"
	f.addMachine(second, "lab")
	nas := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "test", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	lan := f.mustPublish(wire.ServicePublish{Kind: wire.KindSubnet, Name: "lan", Target: "10.0.0.0/24", MachineID: f.machine})
	app := wire.ServicePublish{Kind: wire.KindHostPort, Name: "dashboard", Port: 8000, On: nas.ID, MachineID: f.machine}
	with := func(change func(*wire.ServicePublish)) wire.ServicePublish {
		in := app
		change(&in)
		return in
	}
	dashboard := f.mustPublish(app)
	if !slices.Equal(dashboard.Names, []string{"dashboard.test", "dashboard.test.office"}) || dashboard.FQDN != "dashboard.test.local.example.test" || dashboard.Target != "192.168.1.10" ||
		dashboard.Port != 8000 || dashboard.Address != "" || dashboard.On == nil || *dashboard.On != (wire.ServiceOn{ID: nas.ID, Name: "test", Kind: wire.KindHost}) || !dashboard.ReachableByYou {
		t.Fatalf("dashboard %+v", dashboard)
	}
	// A name is unique under its parent, not across them; a short one across the workspace.
	f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "dashboard", Port: 8080, MachineID: f.machine})
	plex := f.mustPublish(with(func(in *wire.ServicePublish) { in.Name, in.On, in.Target, in.Port = "plex", lan.ID, "10.0.0.7", 32400 }))
	if !slices.Equal(plex.Names, []string{"plex.office"}) || plex.On.Kind != wire.KindSubnet {
		t.Fatalf("plex %+v", plex)
	}
	if moved := f.mustPublish(with(func(in *wire.ServicePublish) { in.Port, in.Scope = 8443, wire.ScopeTopLevel })); moved.ID != dashboard.ID || moved.Port != 8443 ||
		!slices.Equal(moved.Names, []string{"dashboard", "dashboard.test", "dashboard.test.office"}) {
		t.Fatalf("moved %+v", moved)
	}
	var taken *machineservices.NameTakenError
	if _, e := f.publish(f.owner, f.personal, with(func(in *wire.ServicePublish) { in.Name, in.On, in.Target = "dashboard", lan.ID, "10.0.0.7" })); !errors.As(e, &taken) || taken.Holder() != "port 8080" {
		t.Errorf("a name of the machine: %v", e)
	}
	other := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "cam", Target: "192.168.1.11", MachineID: second})
	for name, c := range map[string]struct {
		in   wire.ServicePublish
		want error
	}{
		"nothing to stand on":    {with(func(in *wire.ServicePublish) { in.On = "" }), wire.ErrInvalid},
		"another machine's host": {with(func(in *wire.ServicePublish) { in.On = other.ID }), machineservices.ErrServiceNotFound},
		"an app of the machine":  {with(func(in *wire.ServicePublish) { in.On = f.serviceNamed("plex").ID }), machineservices.ErrServiceNotFound},
		"another target":         {with(func(in *wire.ServicePublish) { in.Target = "192.168.1.99" }), wire.ErrInvalid},
		"no device in the range": {with(func(in *wire.ServicePublish) { in.Name, in.On = "x", lan.ID }), machineservices.ErrNotInSubnet},
		"outside the range":      {with(func(in *wire.ServicePublish) { in.Name, in.On, in.Target = "x", lan.ID, "10.0.1.7" }), machineservices.ErrNotInSubnet},
		"a blocked target":       {with(func(in *wire.ServicePublish) { in.Name, in.On, in.Target = "x", lan.ID, "169.254.169.254" }), wire.ErrTargetRefused},
		"on every machine":       {with(func(in *wire.ServicePublish) { in.Scope = wire.ScopeAllMachines }), wire.ErrInvalid},
		"several ports":          {with(func(in *wire.ServicePublish) { in.Ports = "22" }), wire.ErrInvalid},
	} {
		if _, e := f.publish(f.owner, f.personal, c.in); !errors.Is(e, c.want) {
			t.Errorf("%s: %v, want %v", name, e, c.want)
		}
	}
	if _, e := f.s.ChangeService(f.ctx, f.owner, f.personal, dashboard.ID, wire.ServiceChange{AddPorts: []string{"22"}}); !errors.Is(e, wire.ErrInvalid) {
		t.Errorf("more ports: %v", e)
	}
	// Whom no rule lets in is not told of it, also with a rule on the device.
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, f.team, f.machine, f.owner)
	f.exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, f.team)
	allow := func(service string) {
		t.Helper()
		f.exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,0,false,'account',$2,'service',$3,'private_access',int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, f.team, f.member, service)
	}
	device, e := f.publish(f.owner, f.teamScope, wire.ServicePublish{Kind: wire.KindHost, Name: "test", Target: "192.168.1.10", Ports: "22", MachineID: f.machine})
	if e != nil {
		t.Fatal(e)
	}
	teamApp, e := f.publish(f.owner, f.teamScope, with(func(in *wire.ServicePublish) { in.On, in.Port, in.Scope = device.ID, 8443, wire.ScopeTopLevel }))
	if e != nil {
		t.Fatal(e)
	}
	seen := func() (names []string) {
		t.Helper()
		item, _ := f.item(f.member)
		for _, l := range item.LANServices {
			names = append(names, l.Names[0])
		}
		return names
	}
	if got := seen(); got != nil {
		t.Errorf("without a rule a member sees %q", got)
	}
	allow(device.ID)
	if got := seen(); !slices.Equal(got, []string{"test"}) {
		t.Errorf("with a rule on the device a member sees %q", got)
	}
	allow(teamApp.ID)
	if got := seen(); !slices.Equal(got, []string{"dashboard", "test"}) {
		t.Errorf("with a rule on the app a member sees %q", got)
	}
	if item, _ := f.item(f.member); item.LANServices[0].Port != 8443 || item.LANServices[0].Address != "" {
		t.Errorf("the app is %+v", item.LANServices[0])
	}
	if got := f.get(nas.ID); got.AppCount != 1 {
		t.Errorf("apps on the device: %d", got.AppCount)
	}
	for _, id := range []string{nas.ID, lan.ID} {
		if e := f.s.UnpublishService(f.ctx, f.owner, f.personal, id); e != nil {
			t.Fatal(e)
		}
	}
	page, e := f.s.ListServices(f.ctx, f.owner, f.personal, machineservices.ServiceQuery{MachineID: f.machine, Limit: 50})
	if e != nil || len(page.Items) != 1 || page.Items[0].Kind != wire.KindPort {
		t.Fatalf("left after the device and the network went: %+v %v", page.Items, e)
	}
	if got := f.mustPublish(wire.ServicePublish{Kind: wire.KindHost, Name: "dashboard", Target: "192.168.1.12", MachineID: second}); got.Names[0] != "dashboard" {
		t.Fatalf("its short name is not free again: %+v", got)
	}
}

// Every change a person makes to what a machine serves is one line of the workspace's activity, and a repeat that
// changes nothing is none.
// A team's machine has no switch of its own for automatic private access: the team's policy decides it.
func TestPrivateAccessSwitchOfATeamsMachineIsRefusedPostgres(t *testing.T) {
	f := newServicesFixture(t)
	policy, e := f.s.GetPolicy(f.ctx, f.owner, f.machine)
	if e != nil {
		t.Fatal(e)
	}
	put := func(actor string, generation int64) error {
		_, e := f.s.UpdatePolicy(f.ctx, actor, f.machine, wire.PolicyUpdate{ExpectedGeneration: generation})
		return e
	}
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, f.machine, f.team)
	// The enroller, and somebody who read an older generation: both hear the same.
	for _, generation := range []int64{policy.Generation, policy.Generation + 7} {
		if e = put(f.owner, generation); !errors.Is(e, machineservices.ErrTeamOwned) {
			t.Fatalf("enroller at generation %d: %v", generation, e)
		}
	}
	if e = put(f.member, policy.Generation); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("a member who manages nothing: %v", e)
	}
	f.exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, f.team, f.member)
	f.exec(`UPDATE paperboat.team_members SET role='admin' WHERE team_id=$1 AND account_id=$2`, f.team, f.member)
	f.exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, f.team, f.owner)
	if e = put(f.member, policy.Generation); !errors.Is(e, machineservices.ErrTeamOwned) {
		t.Fatalf("another admin after the enroller left: %v", e)
	}
	if e = put(f.owner, policy.Generation); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("the enroller after leaving: %v", e)
	}
	var auto bool
	if e = f.store.SQL().QueryRowContext(f.ctx, `SELECT personal_auto_enabled FROM paperboat.user_machines WHERE id=$1`, f.machine).Scan(&auto); e != nil || !auto {
		t.Fatalf("a refused change was written: auto=%v %v", auto, e)
	}
}

func TestServiceChangesAreActivityOnPostgres(t *testing.T) {
	f := newServicesFixture(t)
	app := f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine})
	f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 8080, MachineID: f.machine})
	f.mustPublish(wire.ServicePublish{Kind: wire.KindPort, Name: "app", Port: 3000, MachineID: f.machine})
	_, e := f.s.ChangeService(f.ctx, f.owner, f.personal, app.ID, wire.ServiceChange{Name: "web"})
	if e == nil {
		e = f.s.UnpublishService(f.ctx, f.owner, f.personal, app.ID)
	}
	for range 2 {
		if e == nil {
			e = f.s.SetFrontDesk(f.ctx, f.owner, f.personal, f.machine, wire.FrontDesk{Port: 443, Scheme: "https"})
		}
		if e == nil {
			e = f.s.SetExitNode(f.ctx, f.owner, f.personal, f.machine, true)
		}
	}
	if e == nil {
		e = f.s.SetExitNode(f.ctx, f.owner, f.personal, f.machine, false)
	}
	var policy wire.Policy
	if e == nil {
		policy, e = f.s.GetPolicy(f.ctx, f.owner, f.machine)
	}
	if e == nil {
		_, e = f.s.UpdatePolicy(f.ctx, f.owner, f.machine, wire.PolicyUpdate{ExpectedGeneration: policy.Generation})
	}
	if e != nil {
		t.Fatal(e)
	}
	rows, e := f.store.SQL().QueryContext(f.ctx, `SELECT event_type||' '||coalesce(activity_target_name,'-')||' '||coalesce(activity_workspace_id,'-')
 FROM paperboat.audit_events WHERE actor_user_id=$1 ORDER BY cursor_sequence`, f.owner)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var line string
		if e = rows.Scan(&line); e != nil {
			t.Fatal(e)
		}
		got = append(got, line)
	}
	want := []string{"service.published app on office", "service.changed app on office", "service.changed web on office",
		"service.unpublished web on office", "machine.front_desk_changed office", "machine.exit_node_offered office",
		"machine.exit_node_withdrawn office", "machine.private_access_changed office"}
	for i := range want {
		want[i] += " personal:" + f.owner
	}
	if rows.Err() != nil || !slices.Equal(got, want) {
		t.Fatalf("activity:\n%q\nwant\n%q (%v)", got, want, rows.Err())
	}
}
