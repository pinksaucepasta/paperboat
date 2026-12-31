package tunnelv1

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

// A tunnel of a published device: the server fills in the address, only who reaches the device makes one, it follows the
// device to another IP, and it closes when a rule or the end of the service takes the device away.
func TestTunnelOfAServiceOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account, host := f.accounts[0], "mch_tunnel_primary_"+f.suffix
	stranger, strangerHost := f.addAccount(t, "stranger")
	t.Cleanup(grantProPlan(t, f.database, account))
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	nas, app := "pn_nas_"+f.suffix, "pn_app_"+f.suffix
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_account_id,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine',$3,'nas',$2,$3,'host','192.168.31.20','22,443','127.100.128.1')`, nas, host, account)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_account_id,name,machine_id,created_by,kind,target,port,device_id) VALUES($1,'machine',$3,'films',$2,$3,'host_port','192.168.31.20',8096,$4)`, app, host, account, nas)
	create := func(id, by, on, mode string, service ServiceTarget, scheme string) error {
		request := CreateTunnelRequest{Name: id, AccessMode: mode, Origin: OriginRequest{Scheme: scheme}, Service: &service}
		if err := request.atService(); err != nil {
			return err
		}
		key := id + "_" + f.suffix
		_, err := f.repository.Create(ctx, CreateRecord{OperationID: "op_" + key, TunnelID: key, StableEndpointID: testutil.EndpointID(key), StableEndpoint: "https://" + strings.ToLower(strings.ReplaceAll(key, "_", "-")) + ".tunnels.example.test",
			AccountID: by, Name: id, AccessMode: request.AccessMode, Origin: request.Origin, Service: request.Service,
			IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: by, AuditActorID: on, ActorType: "host", HostID: on,
			RequestID: "req_" + key, CorrelationID: "corr_" + key, SourceMachineID: on, AuditEventID: "aud_" + key,
			NewID: func(prefix string) (string, error) { return prefix + "_" + key, nil }, PublicTCPPortMin: 28200, PublicTCPPortMax: 28260})
		return err
	}
	route := func(id string) (address, mode string, stands bool) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT r.origin_address,t.access_mode,paperboat.tunnel_service_stands(r.service_id,t.account_id,t.owner_team_id,t.created_by_host_id,r.origin_address)
 FROM paperboat.tunnel_routes r JOIN paperboat.tunnels t ON t.id=r.tunnel_id WHERE t.id=$1`, id+"_"+f.suffix).Scan(&address, &mode, &stands); err != nil {
			t.Fatal(err)
		}
		return address, mode, stands
	}
	health := func(id string) string {
		t.Helper()
		if err := f.repository.RefreshHealth(ctx, account, []string{id + "_" + f.suffix}); err != nil {
			t.Fatal(err)
		}
		row, err := f.repository.Get(ctx, account, id+"_"+f.suffix)
		if err != nil {
			t.Fatal(err)
		}
		return row.SummaryCode
	}

	// It starts private; public TCP and an app of the device work as well.
	for _, c := range []struct{ id, mode, service, scheme, address, access string }{
		{"web", "", nas, "https", "192.168.31.20:443", AccessPrivate}, {"ssh", AccessPublic, nas, "tcp", "192.168.31.20:22", AccessPublic},
		{"dns", AccessPublic, nas, "udp", "192.168.31.20:22", AccessPublic}, {"films", "", app, "http", "192.168.31.20:8096", AccessPrivate},
	} {
		port := map[string]int{"web": 443, "ssh": 22, "dns": 22, "films": 8096}[c.id]
		if err := create(c.id, account, host, c.mode, ServiceTarget{c.service, port}, c.scheme); err != nil {
			t.Fatalf("%s: %v", c.id, err)
		}
		if address, mode, stands := route(c.id); address != c.address || mode != c.access || !stands {
			t.Errorf("%s: %s %s stands=%v", c.id, address, mode, stands)
		}
	}
	for name, err := range map[string]error{
		"another machine's device":    create("no1", stranger, strangerHost, "", ServiceTarget{nas, 443}, "https"),
		"a service that is not there": create("no2", account, host, "", ServiceTarget{"pn_none", 443}, "https"),
		"another port of an app":      create("no3", account, host, "", ServiceTarget{app, 22}, "http"),
	} {
		if !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := create("no4", account, host, AccessPublic, ServiceTarget{app, 8096}, "udp"); !errors.Is(err, tunnelstore.ErrServiceTCPOnly) {
		t.Errorf("UDP of an app: %v", err)
	}

	// The device gets another address: the tunnel goes on there, in a new configuration of the machine.
	exec(`UPDATE paperboat.machine_port_names SET target='192.168.31.77' WHERE id IN ($1,$2)`, nas, app)
	if code := health("web"); code == serviceUnavailable {
		t.Error("a device that moved counts as gone")
	}
	if err := f.repository.FollowServices(ctx, "follower"); err != nil {
		t.Fatal(err)
	}
	if address, _, stands := route("web"); address != "192.168.31.77:443" || !stands {
		t.Errorf("after the move: %s stands=%v", address, stands)
	}
	var carried bool
	if err := f.database.SQL().QueryRowContext(ctx, `SELECT position('"192.168.31.77:443"' IN convert_from(snapshot,'UTF8'))>0 AND position($2 IN convert_from(snapshot,'UTF8'))>0
 FROM paperboat.tunnel_config_generations WHERE tunnel_id=$1 ORDER BY generation DESC LIMIT 1`, "web_"+f.suffix, nas).Scan(&carried); err != nil || !carried {
		t.Errorf("the machine is not told the new address and the service: %v", err)
	}

	// A rule closes one port of the device, and the tunnel on it alone.
	exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{"rules":[]}','x')`, account)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,service_machine,service_kind,service_target,action,ports)
 SELECT id,1,true,'account',$1,'service',$2,$3,'host','192.168.31.77','private_access','[443,444)' FROM paperboat.workspace_policies WHERE owner_account=$1`, account, nas, host)
	if _, _, stands := route("web"); stands || health("web") != serviceUnavailable {
		t.Errorf("a denied port stands=%v health=%s", stands, health("web"))
	}
	if _, _, stands := route("ssh"); !stands {
		t.Error("the deny closed another port")
	}
	if err := create("no5", account, host, "", ServiceTarget{nas, 443}, "https"); !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
		t.Errorf("a tunnel to a denied port: %v", err)
	}
	// Its machine and edges hear it once, a paused tunnel is not opened again, and the address follows only while access stands.
	topic := func() (n int64) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='tunnels'`, host).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	toldClosed := func() (closed bool) {
		t.Helper()
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT service_closed FROM paperboat.tunnel_routes WHERE tunnel_id=$1`, "web_"+f.suffix).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		return closed
	}
	follow := func() {
		t.Helper()
		if err := f.repository.FollowServices(ctx, "follower"); err != nil {
			t.Fatal(err)
		}
	}
	before := topic()
	exec(`UPDATE paperboat.machine_port_names SET target='192.168.31.78' WHERE id=$1`, nas)
	exec(`UPDATE paperboat.workspace_policy_rules SET service_target='192.168.31.78' WHERE target_id=$1`, nas)
	follow()
	told := topic()
	if told == before || !toldClosed() {
		t.Error("the machine is not told of a closed service")
	}
	if address, _, _ := route("web"); address != "192.168.31.77:443" {
		t.Errorf("a closed tunnel followed its device to %s", address)
	}
	if code := health("web"); code != serviceUnavailable {
		t.Errorf("a closed tunnel whose device moved says %s", code)
	}
	follow()
	if topic() != told {
		t.Error("the machine is told again of what it knows")
	}
	turn := func(id, state string) error {
		row, err := f.repository.Get(ctx, account, id+"_"+f.suffix)
		if err != nil {
			t.Fatal(err)
		}
		key := state + "_" + id + "_" + f.suffix
		_, err = f.repository.Transition(ctx, StateRecord{OperationID: "op_" + key, AuditEventID: "aud_" + key, TunnelID: row.ID, AccountID: account, DesiredState: state,
			ExpectedGeneration: row.Generation, IdempotencyKey: key, RequestHash: sha256.Sum256([]byte(key)), ActorID: account, AuditActorID: account, ActorType: "user", CorrelationID: key})
		return err
	}
	if err := turn("web", DesiredPaused); err != nil {
		t.Fatal(err)
	}
	if err := turn("web", DesiredActive); !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
		t.Errorf("resumed a closed tunnel: %v", err)
	}
	exec(`DELETE FROM paperboat.workspace_policies WHERE owner_account=$1`, account)
	follow()
	if address, _, _ := route("web"); address != "192.168.31.77:443" {
		t.Errorf("a paused tunnel followed its device to %s", address)
	}
	if err := turn("web", DesiredActive); err != nil {
		t.Fatal(err)
	}
	told = topic()
	follow()
	if topic() == told || toldClosed() {
		t.Error("the machine is not told of a service that is open again")
	}
	if _, _, stands := route("web"); !stands {
		t.Error("the tunnel did not come back with the access")
	}
	// The service is gone, and its app with it: closed for good, saying so.
	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, nas)
	for _, id := range []string{"web", "ssh", "films"} {
		if _, _, stands := route(id); stands || health(id) != serviceUnavailable {
			t.Errorf("%s of a removed device: stands=%v health=%s", id, stands, health(id))
		}
	}
	if err := f.repository.FollowServices(ctx, "follower"); err != nil {
		t.Errorf("following a removed service: %v", err)
	}
}

// A machine in two teams: what one team denies stays closed for a tunnel of that team, whatever the other one allows.
func TestTunnelOfAServiceKeepsToItsWorkspaceOnPostgres(t *testing.T) {
	f := newTunnelPostgresFixture(t)
	ctx := context.Background()
	account, host, nas := f.accounts[0], "mch_tunnel_primary_"+f.suffix, "pn_nas_"+f.suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.database.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	denies, allows := "team_a_"+f.suffix, "team_b_"+f.suffix
	t.Cleanup(func() {
		for _, table := range []string{"workspace_policies", "team_resource_bindings", "team_members", "billing_workspaces", "teams"} {
			_, _ = f.database.SQL().Exec(`DELETE FROM paperboat.`+table+` WHERE team_id IN ($1,$2)`, denies, allows)
		}
	})
	for _, team := range []string{denies, allows} {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, account)
		exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, account)
		exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$2,$3,true)`, team, host, account)
		exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, team)
	}
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$4,'nas',$2,$3,'host','192.168.31.20','127.100.192.1')`, nas, host, account, allows)
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,service_machine,service_kind,service_target,action,ports)
 SELECT id,1,true,'account',$1,'service',$2,$3,'host','192.168.31.20','private_access','[443,444)' FROM paperboat.workspace_policies WHERE team_id=$4`, account, nas, host, denies)
	for team, want := range map[string]bool{"": false, allows: true, denies: false} {
		var stands bool
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT paperboat.tunnel_service_stands($1,$2,NULLIF($3,''),$4,'192.168.31.20:443')`, nas, account, team, host).Scan(&stands); err != nil || stands != want {
			t.Errorf("in %q: stands=%v %v, want %v", team, stands, err, want)
		}
		if err := f.database.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			_, err := tunnelstore.ServiceAddressTx(ctx, tx, nas, 443, account, team, host, false)
			return err
		}); (err == nil) != want || !want && !errors.Is(err, tunnelstore.ErrServiceUnavailable) {
			t.Errorf("creating in %q: %v", team, err)
		}
	}

	// The machine is the team's: a tunnel of its service goes on without anybody's right to it, and one of another workspace's
	// service never does.
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, host, allows)
	defer exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
	for _, change := range []struct {
		what, query, value string
		want               bool
	}{
		{"its team's service", `UPDATE paperboat.machine_port_names SET owner_team_id=$2 WHERE id=$1`, allows, true},
		{"after everybody left", `UPDATE paperboat.team_members SET active=false WHERE $1<>'' AND team_id=$2`, allows, true},
		{"another team's service", `UPDATE paperboat.machine_port_names SET owner_team_id=$2 WHERE id=$1`, denies, false},
		{"a personal service", `UPDATE paperboat.machine_port_names SET owner_team_id=NULL,owner_account_id=$2 WHERE id=$1`, account, false},
	} {
		exec(change.query, nas, change.value)
		var stands bool
		if err := f.database.SQL().QueryRowContext(ctx, `SELECT paperboat.tunnel_service_stands($1,$2,$3,$4,'192.168.31.20:443')`, nas, account, allows, host).Scan(&stands); err != nil || stands != change.want {
			t.Errorf("on the team's machine, %s: stands=%v %v, want %v", change.what, stands, err, change.want)
		}
	}
}
