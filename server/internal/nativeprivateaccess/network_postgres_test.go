package nativeprivateaccess

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/resourceusage"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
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
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if e := db.Migrate(context.Background(), store); e != nil {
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
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine',$5,'nas',$3,$4,'host','192.168.1.10','445','127.100.128.1'),($2,'machine',$5,'lan',$3,$4,'subnet','10.1.0.0/24',NULL,NULL)`, host, subnet, machine, publisher, team)
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, team)
	rule := func(deny bool, account, targetKind, targetID, action string, from, to int) {
		t.Helper()
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_port)
		 SELECT p.id,0,$2,'account',$3,$4,$5,$6,int4range($7,$8,'[]'),n.machine_id,n.kind,n.target,n.port FROM paperboat.workspace_policies p LEFT JOIN paperboat.machine_port_names n ON n.id=$5 WHERE p.team_id=$1`, team, deny, account, targetKind, targetID, action, from, to)
	}
	rule(false, member, "service", host, "private_access", 22, 22)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.bandwidth_events WHERE workspace_hash=hashtextextended($1,0)`, "team:"+team)
		for _, q := range []string{`DELETE FROM paperboat.native_usage_reporting_status WHERE machine_id=$1`,
			`DELETE FROM paperboat.native_usage_authorities WHERE machine_id=$1`, `DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`, `DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`,
			`DELETE FROM paperboat.flow_events WHERE dst_machine_id=$1`, `DELETE FROM paperboat.flow_ingest_hours WHERE machine_id=$1`,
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
	resolver.Flows = flowlog.New(store, config.Default().Business)
	protocol := "tcp"
	grant := func(actor, kind, service, address string) (Target, error) {
		_, port, _ := net.SplitHostPort(address)
		in := "" // the publisher chose the exit node in Personal, the others in the team
		if kind == "machine_exit" {
			if in = team; actor == publisher {
				in = "personal"
			}
		}
		return resolver.ResolveNativePrivate(ctx, Request{AccountID: actor, UserID: actor, CLIClientSessionID: actor, OperationID: "lan-" + actor, ResourceKind: kind, ResourceID: machine, RouteID: protocol + ":" + port, Protocol: protocol, ServiceID: service, TargetAddress: address, Workspace: in})
	}
	// The member holds a rule on one service: nothing else of the machine, its own port included.
	exec(`INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) VALUES($1,NULL),($1,$2)`, machine, team)
	for _, c := range []struct {
		name, kind, service, address string
	}{{"the subnet beside it", "machine_lan_service", subnet, "10.1.0.7:22"}, {"another host", "machine_lan_service", host, "192.168.1.11:22"}, {"the exit node", "machine_exit", "", "example.test:443"}} {
		if _, err := grant(member, c.kind, c.service, c.address); !errors.Is(err, ErrDenied) {
			t.Errorf("a rule on one service: %s: %v, want refused", c.name, err)
		}
	}
	exec(`DELETE FROM paperboat.machine_exit_offers WHERE machine_id=$1`, machine)
	port := func(actor string) error {
		_, err := resolver.ResolveNativePrivate(ctx, Request{AccountID: actor, UserID: actor, CLIClientSessionID: actor, OperationID: "port-" + actor, ResourceKind: "machine_service", ResourceID: machine, RouteID: "tcp:8080", Protocol: "tcp"})
		return err
	}
	if err := port(publisher); !errors.Is(err, ErrServiceNotAnnounced) {
		t.Errorf("the publisher's own machine port: %v, want allowed but not announced", err)
	}
	if err := port(member); !errors.Is(err, ErrDenied) {
		t.Errorf("a rule on one service: the machine's own port: %v, want refused", err)
	}
	// An app on a device opens its one TCP port of its one target, and only to whom a rule on the app lets in.
	web := "pn_lanapp" + s
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,port,network_id) VALUES($1,'machine',$5,'lanapp',$2,$3,'host_port','10.1.0.7',8000,$4)`, web, machine, publisher, subnet, team)
	if _, err := grant(member, "machine_lan_service", web, "10.1.0.7:8000"); !errors.Is(err, ErrDenied) {
		t.Errorf("an app no rule gives: %v", err)
	}
	rule(false, member, "service", web, "private_access", 1, 65535)
	for _, actor := range []string{publisher, member} {
		if got, err := grant(actor, "machine_lan_service", web, "10.1.0.7:8000"); err != nil || got.TargetAddress != "10.1.0.7:8000" {
			t.Errorf("an app on a device: %+v %v", got, err)
		}
		for _, address := range []string{"10.1.0.7:22", "10.1.0.8:8000", "192.168.1.10:8000"} {
			if _, err := grant(actor, "machine_lan_service", web, address); !errors.Is(err, ErrDenied) {
				t.Errorf("an app on a device opens %s: %v", address, err)
			}
		}
		protocol = "udp"
		if _, err := grant(actor, "machine_lan_service", web, "10.1.0.7:8000"); !errors.Is(err, ErrDenied) {
			t.Errorf("an app on a device over udp: %v", err)
		}
		protocol = "tcp"
	}
	if _, err := grant(member, "machine_lan_service", subnet, "10.1.0.7:8000"); !errors.Is(err, ErrDenied) {
		t.Errorf("a rule on an app opens the network: %v", err)
	}
	rule(false, member, "machine_services", machine, "private_access", 445, 445)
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
		protocol = "udp" // a rule names a port: UDP is exactly as reachable as TCP
		datagrams, err := grant(c.actor, c.kind, c.service, c.address)
		if !errors.Is(err, c.want) || (err == nil && (datagrams.Protocol != "udp" || !strings.HasPrefix(datagrams.RouteID, "udp:") || datagrams.TargetAddress != c.address)) {
			t.Errorf("%s over udp: %+v %v, want %v", c.name, datagrams, err, c.want)
		}
		protocol = "tcp"
		got, err := grant(c.actor, c.kind, c.service, c.address)
		if !errors.Is(err, c.want) || (err == nil && (got.TargetAddress != c.address || got.ResourceKind != c.kind || got.AccessSessionID == "" || got.BootID == "")) {
			t.Errorf("%s: %+v %v, want %v", c.name, got, err, c.want)
		}
	}

	// A rule on a service is no permission on its machine.
	var held []string
	if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(json_agg(c),'[]') FROM unnest(ARRAY['terminal','exec','managed_ssh','files','tunnel_manage','private_access']) c
	 WHERE paperboat.machine_capability_allowed($1,$2,c) OR paperboat.team_machine_capability_allowed($1,$3,$2,c)`, member, machine, team).Scan(jsonInto{&held}); err != nil || len(held) != 0 {
		t.Errorf("a rule on a service gave its machine's %v, %v", held, err)
	}

	// The binding stays current while the service is published, and ends when it is not.
	target, err := grant(member, "machine_lan_service", host, "192.168.1.10:22")
	if err != nil {
		t.Fatal(err)
	}
	// The machine's signed network renews on peer_network: a member it only knows by a session is new to it with each one.
	told := func(what string, want int64, open func()) {
		t.Helper()
		count := func() (n int64) {
			if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='peer_network'`, machine).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := count()
		open()
		if got := count() - before; got != want {
			t.Errorf("%s: the machine's network was announced %d times, want %d", what, got, want)
		}
	}
	regrant := func() {
		if target, err = grant(member, "machine_lan_service", host, "192.168.1.10:22"); err != nil {
			t.Fatal(err)
		}
	}
	told("a session in use", 0, regrant)
	exec(`UPDATE paperboat.user_machine_access_sessions SET expires_at=now()-interval '1 second' WHERE id=$1`, target.AccessSessionID)
	told("a new session once the last expired", 1, regrant)
	current := func(target Target) error {
		answer, err := resolver.MachineServiceCurrent(ctx, Request{AccountID: target.UserID, UserID: target.UserID, CLIClientSessionID: target.UserID, ResourceKind: target.ResourceKind, ResourceID: machine, RouteID: target.RouteID, Protocol: "tcp"}, target.AccessSessionID, target)
		if raw, _ := json.Marshal(answer); err == nil && strings.Contains(string(raw), `"service":{"id":"`+host+`","kind":"host","target":"192.168.1.10","network":""}`) != (target.ResourceKind == "machine_lan_service") {
			t.Fatalf("the publishing machine is told %s for a %s grant", raw, target.ResourceKind)
		}
		return err
	}
	if err := current(target); err != nil {
		t.Fatalf("current: %v", err)
	}
	checkSessionPort := func(what, sessionID string, wantPort sql.NullInt64, wantName, wantRoute string) {
		t.Helper()
		var port sql.NullInt64
		if err := store.SQL().QueryRowContext(ctx, `SELECT machine_service_port FROM paperboat.user_machine_access_sessions WHERE id=$1`, sessionID).Scan(&port); err != nil || port != wantPort {
			t.Fatalf("%s session port = %+v, want %+v (%v)", what, port, wantPort, err)
		}
		var kind, name, route string
		if err := store.SQL().QueryRowContext(ctx, `SELECT resource_kind,resource_name,resource_route_id FROM paperboat.native_usage_authorities WHERE access_session_id=$1`, sessionID).Scan(&kind, &name, &route); err != nil || kind != "machine_service" || name != wantName || route != wantRoute {
			t.Fatalf("%s usage authority = (%q,%q,%q), want (machine_service,%q,%q) (%v)", what, kind, name, route, wantName, wantRoute, err)
		}
	}
	checkSessionPort("lan service", target.AccessSessionID, sql.NullInt64{Int64: 22, Valid: true}, "gateway:22", "tcp:22")
	protocol = "udp"
	datagrams, err := grant(member, "machine_lan_service", host, "192.168.1.10:22")
	protocol = "tcp"
	if err != nil || current(datagrams) != nil {
		t.Fatalf("udp binding: %+v %v %v", datagrams, err, current(datagrams))
	}
	if datagrams.RouteID = "tcp:22"; !errors.Is(current(datagrams), ErrDenied) {
		t.Fatal("a UDP binding passed as TCP")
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
	exec(`INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) VALUES($1,NULL),($1,$2)`, machine, team)
	exit, err := grant(publisher, "machine_exit", "", "example.test:443")
	if err != nil || exit.ResourceKind != "machine_exit" {
		t.Fatalf("owner exit: %+v %v", exit, err)
	}
	if _, err := grant(member, "machine_exit", "", "93.184.216.34:443"); !errors.Is(err, ErrDenied) {
		t.Fatalf("exit without a rule: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET online=false,state='offline' WHERE id=$1`, machine)
	if _, err := grant(publisher, "machine_exit", "", "example.test:443"); !errors.Is(err, ErrMachineOffline) {
		t.Fatalf("an exit node that is offline: %v", err)
	}
	if _, err := grant(member, "machine_exit", "", "93.184.216.34:443"); !errors.Is(err, ErrDenied) {
		t.Fatalf("an offline exit node without a rule: %v", err)
	}
	exec(`UPDATE paperboat.user_machines SET online=true,state='online' WHERE id=$1`, machine)
	rule(false, member, "machine", machine, "exit_node", 1, 65535)
	memberExit, err := grant(member, "machine_exit", "", "93.184.216.34:443")
	if err != nil {
		t.Fatalf("exit by rule: %v", err)
	}
	if err := current(memberExit); err != nil {
		t.Fatalf("exit current: %v", err)
	}
	// Exit node sessions store no destination port, are reused across destinations, stay in peer_network_access_sessions,
	// and report usage without a port.
	checkSessionPort("exit node", memberExit.AccessSessionID, sql.NullInt64{}, "gateway", "")
	secondExit, err := grant(member, "machine_exit", "", "93.184.216.35:8443")
	if err != nil || secondExit.AccessSessionID != memberExit.AccessSessionID {
		t.Fatalf("exit session not reused for second destination: first=%s second=%+v err=%v", memberExit.AccessSessionID, secondExit, err)
	}
	if err := current(secondExit); err != nil {
		t.Fatalf("reused exit current: %v", err)
	}
	var listed bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.peer_network_access_sessions($1,$2,now(),ARRAY[]::text[]) WHERE id=$3)`, member, member, memberExit.AccessSessionID).Scan(&listed); err != nil || !listed {
		t.Fatalf("exit session missing from peer_network_access_sessions: %v %v", listed, err)
	}
	var admittedAt time.Time
	if err := store.SQL().QueryRowContext(ctx, `SELECT admitted_at FROM paperboat.native_usage_authorities WHERE access_session_id=$1`, memberExit.AccessSessionID).Scan(&admittedAt); err != nil {
		t.Fatal(err)
	}
	usageStart := admittedAt.UTC().Truncate(time.Minute)
	usageEnd := usageStart.Add(time.Minute)
	usage := resourceusage.New(store)
	usage.Now = func() time.Time { return usageEnd.Add(time.Minute) }
	receipt, err := usage.RecordNative(ctx, machine, 1, resourceusage.NativeBatch{Reports: []resourceusage.NativeReport{{
		AccessSessionID: memberExit.AccessSessionID, StreamID: "exit-stream", Consumer: "private_tcp", Mode: "direct",
		IntervalStart: usageStart, IntervalEnd: usageEnd, UploadBytes: 11, DownloadBytes: 13,
	}}})
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("record exit usage: %+v %v", receipt, err)
	}
	gotUsage, err := usage.Get(ctx, publisher, workspace.Scope{ID: team, TeamID: team}, resourceusage.Query{Start: usageStart, End: usageEnd.Add(time.Minute), ResourceID: machine})
	if err != nil {
		t.Fatal(err)
	}
	var foundExit bool
	for _, res := range gotUsage.Resources {
		if res.Kind != "machine_service" {
			continue
		}
		if strings.Contains(res.Name, ":") || res.RouteID != "" {
			t.Fatalf("exit usage named a port: %+v", res)
		}
		if res.ID == machine && res.Name == "gateway" && res.Upload == 11 && res.Download == 13 {
			foundExit = true
		}
	}
	if !foundExit {
		t.Fatalf("exit usage missing portless machine_service row: %+v", gotUsage.Resources)
	}
	// With the team's SSO sign-in due, whom a rule lets in is told so. Nobody gets in, and whom no rule lets in reads the
	// plain refusal.
	nas := "pn_nas2" + s
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$4,'nas2',$2,$3,'host','192.168.1.20','127.100.128.9')`, nas, machine, publisher, team)
	rule(false, member, "service", nas, "private_access", 22, 22)
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team)
	for _, c := range []struct {
		actor, kind, service, address string
		want                          error
	}{
		{member, "machine_lan_service", nas, "192.168.1.20:22", teams.ErrSSORequired},
		{member, "machine_exit", "", "93.184.216.34:443", teams.ErrSSORequired},
		{stranger, "machine_lan_service", nas, "192.168.1.20:22", ErrDenied},
		{stranger, "machine_exit", "", "93.184.216.34:443", ErrDenied},
	} {
		if _, err := grant(c.actor, c.kind, c.service, c.address); err != c.want {
			t.Errorf("SSO sign-in due, %s to %s: %v, want %v", c.actor, c.address, err, c.want)
		}
	}
	// Whoever published a service reaches it without a rule.
	exec(`UPDATE paperboat.machine_port_names SET created_by=$2 WHERE id=$1`, nas, stranger)
	if _, err := grant(stranger, "machine_lan_service", nas, "192.168.1.20:22"); err != teams.ErrSSORequired {
		t.Errorf("SSO sign-in due, the publisher: %v", err)
	}
	exec(`UPDATE paperboat.machine_port_names SET created_by=$2 WHERE id=$1`, nas, publisher)
	exec(`UPDATE paperboat.team_members SET sso_exempt=true WHERE team_id=$1 AND account_id=$2`, team, member)
	if _, err := grant(member, "machine_lan_service", nas, "192.168.1.20:22"); err != nil {
		t.Fatalf("an exempt member: %v", err)
	}
	var recorded bool
	if err := store.SQL().QueryRowContext(ctx, `SELECT sso_bypass_recorded_at IS NOT NULL FROM paperboat.team_members WHERE team_id=$1 AND account_id=$2`, team, member).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("an exempt member's access without the SSO sign-in is recorded: %v %v", recorded, err)
	}
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, team)
	if memberExit, err = grant(member, "machine_exit", "", "93.184.216.34:443"); err != nil { // the due sign-in may have ended the first
		t.Fatal(err)
	}

	// A deny on a published host closes it on every route of the machine: itself, the subnet around it, a second service on
	// it, the exit node, and the service published again. Its neighbours stay open.
	publish := func(name, kind, target, address string) string {
		t.Helper()
		exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$8,$2,$3,$4,$5,$6,nullif($7,'')::inet)`, "pn_"+name+s, name, machine, publisher, kind, target, address, team)
		return "pn_" + name + s
	}
	cam, wide, twin := publish("cam", "host", "192.168.7.10", "127.100.128.11"), publish("wide", "subnet", "192.168.7.0/24", ""), publish("twin", "host", "192.168.7.10", "127.100.128.12")
	public, named := publish("public", "host", "93.184.216.40", "127.100.128.13"), publish("named", "host", "db.example.test", "127.100.128.14")
	rule(false, stranger, "all_services", "", "private_access", 1, 65535)
	rule(false, stranger, "machine", machine, "exit_node", 1, 65535)
	before, err := grant(stranger, "machine_lan_service", wide, "192.168.7.10:22")
	if err != nil {
		t.Fatalf("before the deny: %v", err)
	}
	for _, service := range []string{cam, public, named} {
		rule(true, stranger, "service", service, "private_access", 22, 443)
	}
	if err := current(before); !errors.Is(err, ErrDenied) {
		t.Fatalf("a deny kept a running session through the subnet: %v", err)
	}
	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, cam)
	again := publish("again", "host", "192.168.7.10", "127.100.128.15")
	for _, c := range []struct {
		name, kind, service, address string
		want                         error
	}{
		{"published again", "machine_lan_service", again, "192.168.7.10:22", ErrDeniedByRule},
		{"a second service", "machine_lan_service", twin, "192.168.7.10:22", ErrDeniedByRule},
		{"the subnet", "machine_lan_service", wide, "192.168.7.10:22", ErrDeniedByRule},
		{"the subnet, a port the deny leaves", "machine_lan_service", wide, "192.168.7.10:8080", nil},
		{"the subnet, a neighbour", "machine_lan_service", wide, "192.168.7.11:22", nil},
		{"the host itself", "machine_lan_service", public, "93.184.216.40:443", ErrDeniedByRule},
		{"the exit node", "machine_exit", "", "93.184.216.40:443", ErrDeniedByRule},
		{"the exit node, by name", "machine_exit", "", "db.example.test:443", ErrDeniedByRule},
		{"the exit node, elsewhere", "machine_exit", "", "93.184.216.41:443", nil},
	} {
		if _, err := grant(stranger, c.kind, c.service, c.address); !errors.Is(err, c.want) {
			t.Errorf("denied host through %s: %v, want %v", c.name, err, c.want)
		}
	}
	// A deny on a subnet closes the hosts in it that are published on their own.
	rule(true, stranger, "service", wide, "private_access", 9000, 9000)
	if _, err := grant(stranger, "machine_lan_service", twin, "192.168.7.10:9000"); !errors.Is(err, ErrDeniedByRule) {
		t.Errorf("a host in a denied subnet: %v", err)
	}
	// A name is resolved on the publishing machine only: it is told what the address may not be.
	elsewhere, err := grant(stranger, "machine_exit", "", "other.example.test:443")
	if err != nil {
		t.Fatal(err)
	}
	answer, err := resolver.MachineServiceCurrent(ctx, Request{AccountID: stranger, UserID: stranger, CLIClientSessionID: stranger, ResourceKind: elsewhere.ResourceKind, ResourceID: machine, RouteID: elsewhere.RouteID, Protocol: "tcp"}, elsewhere.AccessSessionID, elsewhere)
	if slices.Sort(answer.Denied); err != nil || !slices.Equal(answer.Denied, []string{"192.168.7.10", "93.184.216.40", "db.example.test"}) {
		t.Fatalf("denied targets = %v, %v", answer.Denied, err)
	}

	// A deny on the machine closes a port that a service: rule names, and a deny on the service closes the machine's port.
	for name, port := range map[string]int{"web": 3000, "db": 5432} {
		exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,port) VALUES($1,'machine',$6,$2,$3,$4,'port',$5)`, "pn_"+name+s, name, machine, publisher, port, team)
	}
	reach := func(port int) (allowed bool) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.machine_service_authorities($1,$2,$3))`, stranger, machine, port).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		return allowed
	}
	rule(false, stranger, "machine", machine, "private_access", 3000, 3001)
	if !reach(3000) || !reach(3001) || !reach(5432) {
		t.Fatal("ports closed before the denies")
	}
	rule(true, stranger, "machine", machine, "private_access", 5432, 5432)
	rule(true, stranger, "service", "pn_web"+s, "private_access", 1, 65535)
	if reach(3000) || !reach(3001) || reach(5432) {
		t.Fatalf("after the denies: 3000 %v, 3001 %v, 5432 %v; want only 3001", reach(3000), reach(3001), reach(5432))
	}
	exec(`UPDATE paperboat.machine_port_names SET port=3001 WHERE id=$1`, "pn_web"+s)
	if reach(3001) {
		t.Fatal("moving a denied service to another port opened the port")
	}
	networkAddressGrants(t, exec, team, member, stranger, publish("flat", "subnet", "192.168.31.0/24", ""), publish("cam2", "host", "192.168.31.50", "127.100.128.16"),
		func(actor, service, address string) (Target, error) {
			return grant(actor, "machine_lan_service", service, address)
		},
		func(target Target) (Current, error) {
			return resolver.MachineServiceCurrent(ctx, Request{AccountID: target.UserID, UserID: target.UserID, CLIClientSessionID: target.UserID, ResourceKind: target.ResourceKind, ResourceID: machine, RouteID: target.RouteID, Protocol: "tcp"}, target.AccessSessionID, target)
		})
	exec(`DELETE FROM paperboat.machine_exit_offers WHERE machine_id=$1`, machine)
	if !revoked(memberExit.AccessSessionID) {
		t.Fatal("ending the offer kept the exit session active")
	}

	// An offer is one workspace's. Offered in Personal, the machine is no exit node of the team, for anybody.
	offer := func(in any) {
		exec(`INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) VALUES($1,$2)`, machine, in)
	}
	rule(false, member, "machine", machine, "exit_node", 1, 65535) // networkAddressGrants left the member none
	exits := func(actor string) (Target, error) { return grant(actor, "machine_exit", "", "93.184.216.34:443") }
	workspaces := func(actor string) (in string) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(string_agg(coalesce(team_id,'personal'),' ' ORDER BY team_id NULLS FIRST),'') FROM paperboat.machine_exit_authorities($1,$2)`, actor, machine).Scan(&in); err != nil {
			t.Fatal(err)
		}
		return in
	}
	offer(nil)
	if got := workspaces(publisher); got != "personal" {
		t.Fatalf("offered in Personal, the owner may use it in %q", got)
	}
	if _, err := exits(member); !errors.Is(err, ErrDenied) {
		t.Fatalf("a Personal offer let a team member out: %v", err)
	}
	own, err := exits(publisher)
	if err != nil {
		t.Fatal(err)
	}
	// Offered in the team too, each ends alone, and the sessions through it with it.
	offer(team)
	if got := workspaces(publisher); got != "personal "+team {
		t.Fatalf("offered in both, the owner may use it in %q", got)
	}
	teamExit, err := exits(member)
	if err != nil {
		t.Fatal(err)
	}
	// The workspace the exit node was chosen in decides, not another one that offers it too.
	in := func(workspace string) (session, by string) {
		t.Helper()
		target, err := resolver.ResolveNativePrivate(ctx, Request{AccountID: publisher, UserID: publisher, CLIClientSessionID: publisher, OperationID: "exit-in-" + workspace, ResourceKind: "machine_exit", ResourceID: machine, RouteID: "tcp:443", Protocol: "tcp", TargetAddress: "93.184.216.34:443", Workspace: workspace})
		if errors.Is(err, ErrDenied) {
			return "", "refused"
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(team_id,'personal') FROM paperboat.user_machine_access_sessions WHERE id=$1`, target.AccessSessionID).Scan(&by); err != nil {
			t.Fatal(err)
		}
		return target.AccessSessionID, by
	}
	for workspace, want := range map[string]string{"personal": "personal", team: team, "another-team": "refused"} {
		if _, by := in(workspace); by != want {
			t.Fatalf("chosen in %s it goes out by %s", workspace, by)
		}
	}
	if _, err := resolver.ResolveNativePrivate(ctx, Request{AccountID: publisher, UserID: publisher, CLIClientSessionID: publisher, OperationID: "exit-anywhere", ResourceKind: "machine_exit", ResourceID: machine, RouteID: "tcp:443", Protocol: "tcp", TargetAddress: "93.184.216.34:443"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an exit request that names no workspace: %v", err)
	}
	exec(`DELETE FROM paperboat.machine_exit_offers WHERE machine_id=$1 AND team_id IS NULL`, machine)
	if _, by := in("personal"); by != "refused" {
		t.Fatalf("with the Personal offer ended it goes out by %s", by)
	}
	if !revoked(own.AccessSessionID) || revoked(teamExit.AccessSessionID) || current(teamExit) != nil {
		t.Fatal("ending the Personal offer must end the owner's session and no session of the team")
	}
	offer(nil)
	exec(`DELETE FROM paperboat.machine_exit_offers WHERE machine_id=$1 AND team_id=$2`, machine, team)
	if !revoked(teamExit.AccessSessionID) || !errors.Is(current(teamExit), ErrDenied) || workspaces(publisher) != "personal" {
		t.Fatal("ending the team's offer must end the team's sessions and keep the Personal offer")
	}
	// Leaving the team ends its offer, and coming back does not bring it back; moving takes no offer along.
	offer(team)
	exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE resource_id=$1`, machine)
	exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE resource_id=$1`, machine)
	if got := workspaces(publisher); got != "personal" {
		t.Fatalf("shared again, the owner may use it in %q", got)
	}
	offer(team)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine, team)
	if got := workspaces(publisher) + workspaces(member); got != "" {
		t.Fatalf("moved to the team, it is still offered in %q", got)
	}
	// The team's machine stays its exit node and the way into its networks when the account of whoever added it ends.
	offer(team)
	behind := publish("moved", "subnet", "192.168.31.0/24", "")
	rule(false, member, "service", behind, "private_access", 80, 80)
	for _, status := range []string{"active", "suspended", "deleted"} {
		exec(`UPDATE paperboat.users SET status=$2 WHERE id=$1`, publisher, status)
		if _, err := exits(member); err != nil {
			t.Errorf("the exit node, its adder %s: %v", status, err)
		}
		if _, err := grant(member, "machine_lan_service", behind, "192.168.31.17:80"); err != nil {
			t.Errorf("the network behind it, its adder %s: %v", status, err)
		}
	}
	exec(`UPDATE paperboat.users SET status='active' WHERE id=$1`, publisher)
	exec(`UPDATE paperboat.cli_client_sessions SET state='active',revoked_at=NULL WHERE user_id=$1`, publisher) // it ended with the account
	exec(`DELETE FROM paperboat.machine_exit_offers WHERE machine_id=$1 AND team_id=$2`, machine, team)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, machine)

	// A machine service session keeps its port in both the session and its usage authority.
	exec(`UPDATE paperboat.machine_service_snapshots SET services='[{"port":8080,"address_family":"ipv4"}]'::jsonb WHERE machine_id=$1`, machine)
	svcTarget, err := resolver.ResolveNativePrivate(ctx, Request{AccountID: publisher, UserID: publisher, CLIClientSessionID: publisher, OperationID: "svc-" + publisher, ResourceKind: "machine_service", ResourceID: machine, RouteID: "tcp:8080", Protocol: "tcp"})
	if err != nil {
		t.Fatalf("machine service grant: %v", err)
	}
	checkSessionPort("machine service", svcTarget.AccessSessionID, sql.NullInt64{Int64: 8080, Valid: true}, "gateway:8080", "tcp:8080")

	// Every refusal above is in the network log with what was asked, an exit node's never with a destination.
	resolver.Flows.Wait()
	var refusals []string
	if err := store.SQL().QueryRowContext(ctx, `SELECT json_agg(DISTINCT concat_ws(' ',consumer,reason,coalesce(target,'-'))) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server'`, machine).Scan(jsonInto{&refusals}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"private_tcp port_not_allowed nas:8080", "private_tcp private_access_off nas:22", "private_tcp team_sso_required nas2:22", "exit_node policy -", "exit_node team_sso_required -"} {
		if !slices.Contains(refusals, want) {
			t.Errorf("refusal %q not logged: %q", want, refusals)
		}
	}
	for _, line := range refusals {
		if strings.HasPrefix(line, "exit_node ") && !strings.HasSuffix(line, " -") {
			t.Errorf("an exit node refusal names a destination: %q", line)
		}
	}
	if err := current(memberExit); !errors.Is(err, ErrDenied) {
		t.Fatalf("exit stayed current after the offer ended: %v", err)
	}
}

// networkAddressGrants checks rules on an IP and on a range of a published subnet where grants are made and renewed.
func networkAddressGrants(t *testing.T, exec func(string, ...any), team, member, other, network, device string,
	grant func(actor, service, address string) (Target, error), current func(Target) (Current, error)) {
	t.Helper()
	exec(`DELETE FROM paperboat.workspace_policy_rules WHERE subject_id=ANY($1::text[])`, []string{member, other})
	rule := func(deny bool, account, within string, from, to int) {
		t.Helper()
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_range)
		 SELECT p.id,0,$2,'account',$3,'service',n.id,'private_access',int4range($5,$6,'[]'),n.machine_id,n.kind,n.target,nullif($7,'') FROM paperboat.workspace_policies p, paperboat.machine_port_names n WHERE p.team_id=$1 AND n.id=$4`,
			team, deny, account, network, from, to, within)
	}
	check := func(when, actor, service string, want map[string]error) {
		t.Helper()
		for address, reason := range want {
			if _, err := grant(actor, service, address); !errors.Is(err, reason) {
				t.Errorf("%s, %s: %v, want %v", when, address, err, reason)
			}
		}
	}
	rule(false, member, "192.168.31.50", 22, 22)
	rule(false, member, "192.168.31.16/28", 80, 80)
	check("some addresses allowed", member, network, map[string]error{"192.168.31.50:22": nil, "192.168.31.50:80": ErrPortNotAllowed, "192.168.31.51:22": ErrDenied,
		"192.168.31.17:80": nil, "192.168.31.31:80": nil, "192.168.31.32:80": ErrDenied, "192.168.31.17:22": ErrPortNotAllowed})
	check("an address opens no device of its own", member, device, map[string]error{"192.168.31.50:22": ErrDenied})
	one, err := grant(member, network, "192.168.31.50:22")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := current(one); err != nil {
		t.Fatalf("current: %v", err)
	}
	beside := one
	beside.TargetAddress = "192.168.31.51:22"
	if _, err := current(beside); !errors.Is(err, ErrDenied) {
		t.Fatalf("the session of one address holds for the next: %v", err)
	}
	rule(true, member, "192.168.31.48/28", 1, 65535)
	if _, err := current(one); !errors.Is(err, ErrDenied) {
		t.Fatalf("a deny kept the running connection: %v", err)
	}
	check("the range around it denied", member, network, map[string]error{"192.168.31.50:22": ErrDeniedByRule, "192.168.31.17:80": nil})

	rule(false, other, "", 1, 65535)
	rule(true, other, "192.168.31.50", 22, 22)
	check("the network without one address", other, network, map[string]error{"192.168.31.50:22": ErrDeniedByRule, "192.168.31.50:80": nil, "192.168.31.51:22": nil})
	neighbour, err := grant(other, network, "192.168.31.51:22")
	if err != nil {
		t.Fatal(err)
	}
	if answer, err := current(neighbour); err != nil || !slices.Equal(answer.Denied, []string{"192.168.31.50"}) {
		t.Fatalf("the machine is told %v, %v", answer.Denied, err)
	}
}

// With a machine bound to two of the actor's teams and team A selected, team B's SSO due, private access off, or
// LAN denial never lands in team A's log: what was asked of team B's service is in team B's, the rest in the machine's own
// workspace. Token and recipe scope refusals stay in the selected team, without the name of another workspace's service.
func TestMultiTeamRefusalsStayOutOfSelectedTeamLogPostgres(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if e := db.Migrate(context.Background(), store); e != nil {
		t.Fatal(e)
	}
	s := fmt.Sprint(time.Now().UnixNano())
	owner, member := "mt-own-"+s, "mt-mem-"+s
	teamA, teamB := "mt-a-"+s, "mt-b-"+s
	machine, envID := "mt-m-"+s, "mt-env-"+s
	nas, cam, wide := "pn_mtnas"+s, "pn_mtcam"+s, "pn_mtwide"+s
	tokID, tokCLI := "mt_tok_"+s, "mt_tok_cli_"+s
	rcpID, rcpCLI := "mt_rcp_"+s, "mt_rcp_cli_"+s
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	accounts := []string{owner, member}
	teamsList := []string{teamA, teamB}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, accounts)
	exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,state,product_code,quantity,period_start,period_end) VALUES('personal:'||$1,$1,'active','pro',1,now()-interval '1 hour',now()+interval '1 hour')`, owner)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$1,$1,'mt','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, member)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, envID, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'mtgw','linux','amd64','/w','online','occupied',true,1)`, machine, owner, envID)
	exec(`INSERT INTO paperboat.machine_service_snapshots(machine_id,installation_generation,boot_id,started_at,generation,services,expires_at,updated_at) VALUES($1,1,'boot-012345678901',now(),1,'[]'::jsonb,now()+interval '1 hour',now())`, machine)
	for _, tm := range teamsList {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, tm, owner)
		exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, tm)
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, tm, owner, member)
		exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, tm, machine, owner)
		exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest,allow_private_access) VALUES($1,1,'{}','sha256:x',true)`, tm)
	}
	exec(`INSERT INTO paperboat.machine_exit_offers(machine_id,team_id) SELECT $1,unnest($2::text[])`, machine, teamsList)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,ports,address) VALUES($1,'machine',$6,'nas',$4,$5,'host','192.168.50.10','445','127.100.128.21'),($2,'machine',$6,'cam',$4,$5,'host','192.168.50.11','445','127.100.128.22'),($3,'machine',$6,'wide',$4,$5,'subnet','192.168.50.0/24',NULL,NULL)`, nas, cam, wide, machine, owner, teamB)
	exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES($1,$2,$3,'mt-tok',sha256(convert_to($1,'UTF8')),'[]'::jsonb,now()+interval '1 day')`, tokID, member, teamA)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,api_token_id,created_at,approved_at) VALUES($1,$2,$1,'mt-tok','desktop','linux',ARRAY['machines:connect'],'active',$3,now(),now())`, tokCLI, member, tokID)
	exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,team_id,name,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,$3,'mt-rcp',sha256(convert_to($1,'UTF8')),now()+interval '1 day')`, rcpID, member, teamA)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,recipe_id,created_at,approved_at) VALUES($1,$2,$1,'mt-rcp','desktop','linux',ARRAY['machines:connect'],'active',$3,now(),now())`, rcpCLI, member, rcpID)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{
			`DELETE FROM paperboat.flow_events WHERE dst_machine_id=$1`,
			`DELETE FROM paperboat.flow_ingest_hours WHERE machine_id=$1`,
			`DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`,
			`DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`,
			`DELETE FROM paperboat.machine_port_names WHERE machine_id=$1`,
			`DELETE FROM paperboat.machine_service_snapshots WHERE machine_id=$1`,
			`DELETE FROM paperboat.user_machines WHERE id=$1`,
		} {
			_, _ = store.SQL().ExecContext(c, q, machine)
		}
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=ANY($1)`, accounts)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.api_tokens WHERE id=$1`, tokID)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.recipes WHERE id=$1`, rcpID)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.billing_workspaces WHERE team_id=ANY($1) OR user_id=$2`, teamsList, owner)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=ANY($1)`, teamsList)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=ANY($1)`, accounts)
	})
	rule := func(tm string, deny bool, targetKind, targetID, action string, from, to int) {
		t.Helper()
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports,service_machine,service_kind,service_target,service_port)
		 SELECT p.id,0,$2,'account',$3,$4,$5,$6,int4range($7,$8,'[]'),n.machine_id,n.kind,n.target,n.port FROM paperboat.workspace_policies p LEFT JOIN paperboat.machine_port_names n ON n.id=$5 WHERE p.team_id=$1`, tm, deny, member, targetKind, targetID, action, from, to)
	}
	clearRules := func() {
		exec(`DELETE FROM paperboat.workspace_policy_rules WHERE policy_id IN (SELECT id FROM paperboat.workspace_policies WHERE team_id=ANY($1))`, teamsList)
	}
	resolver, e := NewSQLResolver(store)
	if e != nil {
		t.Fatal(e)
	}
	resolver.Flows = flowlog.New(store, config.Default().Business)
	selectedA := workspace.WithContext(ctx, workspace.Scope{ID: teamA, TeamID: teamA})
	logsIn := func(ws string) []string {
		t.Helper()
		resolver.Flows.Wait()
		var out []string
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(json_agg(concat_ws(' ',consumer,reason,coalesce(target,'-'))),'[]'::json) FROM paperboat.flow_events WHERE dst_machine_id=$1 AND path_mode='server' AND workspace_id=$2`, machine, ws).Scan(jsonInto{&out}); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out) // written off the asking path, so in no set order
		return out
	}
	resetLogs := func() { exec(`DELETE FROM paperboat.flow_events WHERE dst_machine_id=$1`, machine) }
	ask := func(reqCtx context.Context, cli, kind, service, route, addr string) error {
		proto, _, _ := strings.Cut(route, ":")
		in := ""
		if kind == "machine_exit" {
			in = teamB
		}
		_, err := resolver.ResolveNativePrivate(reqCtx, Request{Workspace: in, AccountID: member, UserID: member, CLIClientSessionID: cli, OperationID: "mt-" + s, ResourceKind: kind, ResourceID: machine, RouteID: route, Protocol: proto, ServiceID: service, TargetAddress: addr})
		return err
	}
	ownWS, wsA, wsB := "personal:"+owner, "team:"+teamA, "team:"+teamB

	// Team B private access off: nothing in team A's log.
	rule(teamB, false, "machine", machine, "private_access", 445, 445)
	rule(teamB, false, "service", nas, "private_access", 445, 445)
	exec(`UPDATE paperboat.workspace_policies SET allow_private_access=false WHERE team_id=$1`, teamB)
	if err := ask(selectedA, member, "machine_service", "", "tcp:445", ""); !errors.Is(err, machineservices.ErrTeamPrivateAccessOff) {
		t.Fatalf("team B private access off (machine): %v", err)
	}
	if err := ask(selectedA, member, "machine_lan_service", nas, "tcp:445", "192.168.50.10:445"); !errors.Is(err, machineservices.ErrTeamPrivateAccessOff) {
		t.Fatalf("team B private access off (lan): %v", err)
	}
	if gotA, gotB, gotOwn := logsIn(wsA), logsIn(wsB), logsIn(ownWS); len(gotA) != 0 || !slices.Equal(gotOwn, []string{"private_tcp private_access_off 445"}) || !slices.Equal(gotB, []string{"private_tcp private_access_off nas:445"}) {
		t.Fatalf("private_access_off logs: teamA=%v teamB=%v own=%v", gotA, gotB, gotOwn)
	}

	// Team B SSO due: nothing in team A's log.
	resetLogs()
	exec(`UPDATE paperboat.workspace_policies SET allow_private_access=true WHERE team_id=$1`, teamB)
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, teamB)
	rule(teamB, false, "machine", machine, "exit_node", 1, 65535)
	for _, c := range []struct {
		kind, service, route, addr string
	}{
		{"machine_service", "", "tcp:445", ""},
		{"machine_lan_service", nas, "tcp:445", "192.168.50.10:445"},
		{"machine_exit", "", "tcp:443", "example.test:443"},
	} {
		if err := ask(selectedA, member, c.kind, c.service, c.route, c.addr); !errors.Is(err, teams.ErrSSORequired) {
			t.Fatalf("team B SSO due (%s): %v", c.kind, err)
		}
	}
	if gotA, gotB, gotOwn := logsIn(wsA), logsIn(wsB), logsIn(ownWS); len(gotA) != 0 || !slices.Equal(gotOwn, []string{"exit_node team_sso_required -", "private_tcp team_sso_required 445"}) || !slices.Equal(gotB, []string{"private_tcp team_sso_required nas:445"}) {
		t.Fatalf("team_sso_required logs: teamA=%v teamB=%v own=%v", gotA, gotB, gotOwn)
	}

	// Team B LAN denial (no authority allows it): in team B's log alone.
	resetLogs()
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, teamB)
	rule(teamB, true, "service", cam, "private_access", 445, 445)
	if err := ask(selectedA, member, "machine_lan_service", cam, "tcp:445", "192.168.50.11:445"); !errors.Is(err, ErrDeniedByRule) {
		t.Fatalf("team B LAN deny: %v", err)
	}
	if err := ask(selectedA, member, "machine_lan_service", nas, "tcp:8080", "192.168.50.10:8080"); !errors.Is(err, ErrPortNotAllowed) {
		t.Fatalf("team B LAN port not allowed: %v", err)
	}
	if gotA, gotB, gotOwn := logsIn(wsA), logsIn(wsB), logsIn(ownWS); len(gotA) != 0 || len(gotOwn) != 0 || !slices.Equal(gotB, []string{"private_tcp policy cam:445", "private_tcp port_not_allowed nas:8080"}) {
		t.Fatalf("LAN denial logs: teamA=%v teamB=%v own=%v", gotA, gotB, gotOwn)
	}

	// Deny rule of a known team (team B supplies authority for the subnet and denies the host): goes to team B's log, not team A's.
	resetLogs()
	clearRules()
	rule(teamB, false, "all_services", "", "private_access", 1, 65535)
	rule(teamB, true, "service", cam, "private_access", 445, 445)
	if err := ask(selectedA, member, "machine_lan_service", wide, "tcp:445", "192.168.50.11:445"); !errors.Is(err, ErrDeniedByRule) {
		t.Fatalf("team B known deny rule: %v", err)
	}
	if gotA, gotB, gotOwn := logsIn(wsA), logsIn(wsB), logsIn(ownWS); len(gotA) != 0 || len(gotOwn) != 0 || !slices.Equal(gotB, []string{"private_tcp policy 192.168.50.11:445"}) {
		t.Fatalf("known team deny logs: teamA=%v teamB=%v own=%v", gotA, gotB, gotOwn)
	}

	// Token and recipe scope refusals stay in the selected team (team A).
	resetLogs()
	tokCtx := auth.WithAPIToken(selectedA, tokID)
	rcpCtx := auth.WithRecipe(selectedA, rcpID, "other-machine")
	for _, c := range []struct {
		ctx                             context.Context
		cli, kind, service, route, addr string
	}{
		{tokCtx, tokCLI, "machine_service", "", "tcp:445", ""},
		{tokCtx, tokCLI, "machine_lan_service", nas, "tcp:445", "192.168.50.10:445"},
		{rcpCtx, rcpCLI, "machine_service", "", "tcp:445", ""},
		{rcpCtx, rcpCLI, "machine_lan_service", nas, "tcp:445", "192.168.50.10:445"},
	} {
		if err := ask(c.ctx, c.cli, c.kind, c.service, c.route, c.addr); !errors.Is(err, ErrDenied) {
			t.Fatalf("scope refusal (%s %s): %v", c.cli, c.kind, err)
		}
	}
	wantA := []string{"private_tcp outside_token_scope 445", "private_tcp outside_token_scope -", "private_tcp outside_recipe_reach 445", "private_tcp outside_recipe_reach -"}
	slices.Sort(wantA)
	if gotA, gotB, gotOwn := logsIn(wsA), logsIn(wsB), logsIn(ownWS); !slices.Equal(gotA, wantA) || len(gotB) != 0 || len(gotOwn) != 0 {
		t.Fatalf("scope refusal logs: teamA=%v (want %v) teamB=%v own=%v", gotA, wantA, gotB, gotOwn)
	}
}

type jsonInto struct{ into any }

func (j jsonInto) Scan(raw any) error {
	switch raw := raw.(type) {
	case []byte:
		return json.Unmarshal(raw, j.into)
	case string:
		return json.Unmarshal([]byte(raw), j.into)
	}
	return fmt.Errorf("json column holds %T", raw)
}
