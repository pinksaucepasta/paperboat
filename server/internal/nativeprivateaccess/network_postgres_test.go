package nativeprivateaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
)

// A published LAN service is reachable by its publisher on any port, by others only on the ports a service: rule of
// a team the machine is shared with gives them; an exit node by its owner once offered, by others through an
// exit_node rule. Targets outside the service, loopback and metadata targets are refused.
func TestLANServiceAndExitGrantsPostgres(t *testing.T) {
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
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if e := db.Migrate(ctx, store); e != nil {
		t.Fatal(e)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	publisher, member, stranger := "lan-pub-"+s, "lan-mem-"+s, "lan-str-"+s
	team, machine, environment := "lan-team-"+s, "lan-m-"+s, "lan-env-"+s
	host, subnet := "pn_host"+s, "pn_net"+s
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	accounts := []string{publisher, member, stranger}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, accounts)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
	 SELECT u,u,u,'lan','desktop','linux',ARRAY['machines:connect'],'active',now(),now() FROM unnest($1::text[]) u`, accounts)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, environment, publisher)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'gateway','linux','amd64','/w','online','occupied',true,1)`, machine, publisher, environment)
	exec(`INSERT INTO paperboat.machine_service_snapshots(machine_id,installation_generation,boot_id,started_at,generation,services,expires_at,updated_at) VALUES($1,1,'boot-012345678901',now(),1,'[]'::jsonb,now()+interval '1 hour',now())`, machine)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, publisher)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true),($1,$4,1,'member',true)`, team, publisher, member, stranger)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, machine, publisher)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine','nas',$3,$4,'host','192.168.1.10','445','127.100.128.1'),($2,'machine','lan',$3,$4,'subnet','10.1.0.0/24',NULL,NULL)`, host, subnet, machine, publisher)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, team)
	rule := func(deny bool, account, targetKind, targetID, action string, from, to int) {
		t.Helper()
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
		 SELECT id,0,$2,'account',$3,$4,$5,$6,int4range($7,$8,'[]') FROM paperboat.workspace_policies WHERE team_id=$1`, team, deny, account, targetKind, targetID, action, from, to)
	}
	rule(false, member, "service", host, "private_access", 22, 22)
	rule(false, member, "machine_services", machine, "private_access", 445, 445)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{`DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`, `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`,
			`DELETE FROM paperboat.machine_port_names WHERE machine_id=$1`, `DELETE FROM paperboat.machine_service_snapshots WHERE machine_id=$1`, `DELETE FROM paperboat.user_machines WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(c, q, machine)
		}
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=ANY($1)`, accounts)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=ANY($1)`, accounts)
	})
	resolver, e := NewSQLResolver(store)
	if e != nil {
		t.Fatal(e)
	}
	grant := func(actor, kind, service, address string) (Target, error) {
		_, port, _ := net.SplitHostPort(address)
		return resolver.ResolveNativePrivate(ctx, Request{AccountID: actor, UserID: actor, CLIClientSessionID: actor, OperationID: "lan-" + actor, ResourceKind: kind, ResourceID: machine, RouteID: "tcp:" + port, Protocol: "tcp", ServiceID: service, TargetAddress: address})
	}
	for _, c := range []struct {
		name, actor, kind, service, address string
		want                                error
	}{
		{"publisher", publisher, "machine_lan_service", host, "192.168.1.10:445", nil},
		{"publisher, port not in the service's list", publisher, "machine_lan_service", host, "192.168.1.10:9999", nil},
		{"publisher, subnet", publisher, "machine_lan_service", subnet, "10.1.0.7:22", nil},
		{"rule on the service", member, "machine_lan_service", host, "192.168.1.10:22", nil},
		{"rule on the machine's services", member, "machine_lan_service", host, "192.168.1.10:445", nil},
		{"port outside the rule", member, "machine_lan_service", host, "192.168.1.10:8080", ErrPortNotAllowed},
		{"no rule", stranger, "machine_lan_service", host, "192.168.1.10:445", ErrDenied},
		{"another host", publisher, "machine_lan_service", host, "192.168.1.11:445", ErrDenied},
		{"outside the range", publisher, "machine_lan_service", subnet, "10.2.0.7:22", ErrDenied},
		{"unpublished", publisher, "machine_lan_service", "pn_missing" + s, "192.168.1.10:445", ErrServiceNotPublished},
		{"loopback target", publisher, "machine_lan_service", host, "127.0.0.1:445", ErrInvalid},
		{"metadata target", publisher, "machine_lan_service", subnet, "169.254.169.254:80", ErrInvalid},
		{"exit not offered", publisher, "machine_exit", "", "example.test:443", ErrDenied},
		{"exit to a private address", publisher, "machine_exit", "", "10.0.0.1:443", ErrInvalid},
		{"machine service with a target", publisher, "machine_service", "", "192.168.1.10:445", ErrInvalid},
	} {
		got, err := grant(c.actor, c.kind, c.service, c.address)
		if !errors.Is(err, c.want) || (err == nil && (got.TargetAddress != c.address || got.ResourceKind != c.kind || got.AccessSessionID == "" || got.BootID == "")) {
			t.Errorf("%s: %+v %v, want %v", c.name, got, err, c.want)
		}
	}

	// The binding stays current while the service is published, and ends when it is not.
	target, err := grant(member, "machine_lan_service", host, "192.168.1.10:22")
	if err != nil {
		t.Fatal(err)
	}
	current := func(target Target) error {
		answer, err := resolver.MachineServiceCurrent(ctx, Request{AccountID: target.UserID, UserID: target.UserID, CLIClientSessionID: target.UserID, ResourceKind: target.ResourceKind, ResourceID: machine, RouteID: target.RouteID, Protocol: "tcp"}, target.AccessSessionID, target)
		if raw, _ := json.Marshal(answer); err == nil && strings.Contains(string(raw), `"service":{"kind":"host","target":"192.168.1.10"}`) != (target.ResourceKind == "machine_lan_service") {
			t.Fatalf("the publishing machine is told %s for a %s grant", raw, target.ResourceKind)
		}
		return err
	}
	if err := current(target); err != nil {
		t.Fatalf("current: %v", err)
	}
	moved := target
	moved.TargetAddress = "192.168.1.11:22"
	if err := current(moved); !errors.Is(err, ErrDenied) {
		t.Fatalf("a binding to another host stayed current: %v", err)
	}

	exec(`UPDATE paperboat.workspace_policies SET allow_private_access=false WHERE team_id=$1`, team)
	if _, err := grant(member, "machine_lan_service", host, "192.168.1.10:22"); !errors.Is(err, machineservices.ErrTeamPrivateAccessOff) {
		t.Fatalf("team switch off: %v", err)
	}
	if err := current(target); !errors.Is(err, ErrDenied) {
		t.Fatalf("team switch off kept the binding: %v", err)
	}
	if _, err := grant(publisher, "machine_lan_service", host, "192.168.1.10:22"); err != nil {
		t.Fatalf("the switch does not take the publisher's own service: %v", err)
	}
	exec(`UPDATE paperboat.workspace_policies SET allow_private_access=true WHERE team_id=$1`, team)
	revoked := func(session string) bool {
		t.Helper()
		var state string
		if err := store.SQL().QueryRowContext(ctx, `SELECT state FROM paperboat.user_machine_access_sessions WHERE id=$1`, session).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state == "revoked"
	}
	if revoked(target.AccessSessionID) {
		t.Fatal("session revoked while its service is published")
	}
	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, host)
	if !revoked(target.AccessSessionID) {
		t.Fatal("unpublishing kept the session active")
	}
	if err := current(target); !errors.Is(err, ErrDenied) {
		t.Fatalf("unpublished service stayed current: %v", err)
	}
	if _, err := grant(member, "machine_lan_service", host, "192.168.1.10:22"); !errors.Is(err, ErrServiceNotPublished) {
		t.Fatalf("unpublished: %v", err)
	}

	// Exit node: the owner once offered; another member through an exit_node rule.
	exec(`UPDATE paperboat.user_machines SET exit_node_offered=true WHERE id=$1`, machine)
	exit, err := grant(publisher, "machine_exit", "", "example.test:443")
	if err != nil || exit.ResourceKind != "machine_exit" {
		t.Fatalf("owner exit: %+v %v", exit, err)
	}
	if _, err := grant(member, "machine_exit", "", "93.184.216.34:443"); !errors.Is(err, ErrDenied) {
		t.Fatalf("exit without a rule: %v", err)
	}
	rule(false, member, "machine", machine, "exit_node", 1, 65535)
	memberExit, err := grant(member, "machine_exit", "", "93.184.216.34:443")
	if err != nil {
		t.Fatalf("exit by rule: %v", err)
	}
	if err := current(memberExit); err != nil {
		t.Fatalf("exit current: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET exit_node_offered=false WHERE id=$1`, machine)
	if !revoked(memberExit.AccessSessionID) {
		t.Fatal("ending the offer kept the exit session active")
	}
	if err := current(memberExit); !errors.Is(err, ErrDenied) {
		t.Fatalf("exit stayed current after the offer ended: %v", err)
	}
}
