package machineservices_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	wire "github.com/pinksaucepasta/paperboat/shared/machineservices"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/server/internal/nativeprivateaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

func TestMachineServicePostgresAuthorityLifecycle(t *testing.T) {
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if e = db.Migrate(context.Background(), store); e != nil {
			t.Fatal(e)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, other, machine, environment, team := "ds-owner-"+suffix, "ds-other-"+suffix, "ds-machine-"+suffix, "ds-env-"+suffix, "ds-team-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active'),($2,$2,$2||'@invalid.test','active')`, owner, other)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$1,$1,'machine service','desktop','linux',ARRAY['machines:connect'],'active',now(),now()),($2,$2,$2,'machine service','desktop','linux',ARRAY['machines:connect'],'active',now(),now())`, owner, other)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, environment, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'office','linux','amd64','/workspace','online','occupied',true,1)`, machine, owner, environment)
	exec(`UPDATE paperboat.user_machines SET seat_state='occupied' WHERE id=$1`, machine)
	s := machineservices.New(store, "local.example.test")
	resolver, e := nativeprivateaccess.NewSQLResolver(store)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	snapshot := wire.Snapshot{Schema: "paperboat.machine-services/v1", InstallationGeneration: 1, BootID: "boot-012345678901", StartedAt: now.Add(-time.Minute), Generation: 1, Services: []wire.Port{{Port: 5432, AddressFamily: "ipv4"}}}
	announce := func() {
		t.Helper()
		if _, e := s.RecordMachineServices(ctx, environment, machine, snapshot, time.Now().UTC()); e != nil {
			t.Fatal(e)
		}
	}
	announce()
	request := func(actor string, port int) nativeprivateaccess.Request {
		return nativeprivateaccess.Request{AccountID: actor, UserID: actor, CLIClientSessionID: actor, OperationID: "machine-service-test", ResourceKind: "machine_service", ResourceID: machine, RouteID: fmt.Sprintf("tcp:%d", port), Protocol: "tcp"}
	}
	denied := func(actor string, port int) {
		t.Helper()
		if _, e := resolver.ResolveNativePrivate(ctx, request(actor, port)); !errors.Is(e, nativeprivateaccess.ErrDenied) {
			t.Fatalf("expected denial: %v", e)
		}
	}
	denied(other, 5432)
	denied(owner, 22)
	var count int
	if e = store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`, machine).Scan(&count); e != nil || count != 0 {
		t.Fatalf("unauthorized request mutated sessions: %d %v", count, e)
	}
	// F21-157: the grant's serializable read replays two serialization failures (40001) instead of failing.
	pending, restore := db.InjectSerializationFailures(2)
	target, e := resolver.ResolveNativePrivate(ctx, request(owner, 5432))
	restore()
	if e != nil || pending() != 0 {
		t.Fatalf("resolve after two forced 40001: err=%v pending=%d", e, pending())
	}
	if target.AccountID != owner || target.TargetAddress != "127.0.0.1:5432" {
		t.Fatalf("target %+v", target)
	}
	var helper *string
	if e = store.SQL().QueryRowContext(ctx, `SELECT helper_terminal_session_id FROM paperboat.user_machine_access_sessions WHERE id=$1`, target.AccessSessionID).Scan(&helper); e != nil || helper != nil {
		t.Fatalf("private access fabricated terminal: %v %v", helper, e)
	}
	// UDP of the same number: refused until announced, then for whom the port's rule allows, and never as TCP.
	datagrams := func(actor string, port int) nativeprivateaccess.Request {
		r := request(actor, port)
		r.RouteID, r.Protocol = fmt.Sprintf("udp:%d", port), "udp"
		return r
	}
	if _, e = resolver.ResolveNativePrivate(ctx, datagrams(owner, 5432)); !errors.Is(e, nativeprivateaccess.ErrServiceNotAnnounced) {
		t.Fatalf("udp port that only TCP announced: %v", e)
	}
	snapshot.Generation++
	snapshot.UDPServices = []wire.Port{{Port: 19132, AddressFamily: "ipv4"}}
	announce()
	game, e := resolver.ResolveNativePrivate(ctx, datagrams(owner, 19132))
	if e != nil || game.Protocol != "udp" || game.TargetScheme != "udp" || game.TargetAddress != "127.0.0.1:19132" {
		t.Fatalf("udp target %+v %v", game, e)
	}
	if _, e = resolver.MachineServiceCurrent(ctx, datagrams(owner, 19132), game.AccessSessionID, game); e != nil {
		t.Fatalf("udp current %v", e)
	}
	if _, e = resolver.ResolveNativePrivate(ctx, request(owner, 19132)); !errors.Is(e, nativeprivateaccess.ErrServiceNotAnnounced) {
		t.Fatalf("tcp port that only UDP announced: %v", e)
	}
	if _, e = resolver.ResolveNativePrivate(ctx, datagrams(other, 19132)); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("outsider over udp: %v", e)
	}
	if items, e := s.List(ctx, owner); e != nil || len(items) != 1 || len(items[0].Services) != 1 || len(items[0].UDPServices) != 1 || items[0].UDPServices[0].Port != 19132 {
		t.Fatalf("owner list %+v %v", items, e)
	}
	low := snapshot
	low.Generation++
	low.UDPServices = []wire.Port{{Port: 53, AddressFamily: "ipv4"}}
	if _, e = s.RecordMachineServices(ctx, environment, machine, low, time.Now().UTC()); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("a system UDP port nobody allowed was announced: %v", e)
	}
	if target, e = resolver.ResolveNativePrivate(ctx, request(owner, 5432)); e != nil {
		t.Fatal(e)
	}
	if current, e := resolver.MachineServiceCurrent(ctx, request(owner, 5432), target.AccessSessionID, target); e != nil || !current.ExpiresAt.After(time.Now()) {
		t.Fatalf("current %v %v", current, e)
	}
	if items, e := s.List(ctx, other); e != nil || len(items) != 0 {
		t.Fatalf("outsider list %v %v", items, e)
	}
	policy, e := s.GetPolicy(ctx, owner, machine)
	if e != nil || !policy.PersonalAutoEnabled {
		t.Fatalf("defaults %+v %v", policy, e)
	}
	if _, e = s.UpdatePolicy(ctx, other, machine, wire.PolicyUpdate{ExpectedGeneration: 1}); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("outsider settings %v", e)
	}
	// F21-157: the policy update replays two serialization failures (40001) instead of failing.
	pending, restore = db.InjectSerializationFailures(2)
	_, e = s.UpdatePolicy(ctx, owner, machine, wire.PolicyUpdate{ExpectedGeneration: policy.Generation})
	restore()
	if e != nil || pending() != 0 {
		t.Fatalf("update policy after two forced 40001: err=%v pending=%d", e, pending())
	}
	denied(owner, 5432)
	if _, e = resolver.MachineServiceCurrent(ctx, request(owner, 5432), target.AccessSessionID, target); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("revoked automatic lease %v", e)
	}
	// Existing explicit lazy policy is an independent allowance, including a low port.
	beforeExplicit, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil || beforeExplicit.AutomaticDiscoveryEnabled || len(beforeExplicit.ExplicitPorts) != 0 {
		t.Fatalf("disabled discovery before explicit: %+v %v", beforeExplicit, e)
	}
	exec(`INSERT INTO paperboat.lazy_access_policies(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at) VALUES($1,$2,$3,$4,$5,1,1,'http','127.0.0.1:22','private','persistent_port',now()+interval '1 hour')`, "ds-policy-"+suffix, "ds-"+suffix+".example.test", owner, environment, machine)
	afterExplicit, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil || afterExplicit.Generation != beforeExplicit.Generation+1 || len(afterExplicit.ExplicitPorts) != 1 || afterExplicit.ExplicitPorts[0].Port != 22 {
		t.Fatalf("explicit discovery did not advance independently: %+v %v", afterExplicit, e)
	}
	stable, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil || stable.Generation != afterExplicit.Generation {
		t.Fatalf("unchanged discovery generation advanced: %+v %v", stable, e)
	}
	machinePolicy, e := s.GetPolicy(ctx, owner, machine)
	if e != nil || machinePolicy.Generation != 2 {
		t.Fatalf("discovery changed native policy generation: %+v %v", machinePolicy, e)
	}
	snapshot.Generation++
	snapshot.Services, snapshot.UDPServices = []wire.Port{{Port: 22, AddressFamily: "ipv4"}}, []wire.Port{{Port: 22, AddressFamily: "ipv4"}} // the allowed address' port, both protocols
	announce()
	explicit, e := resolver.ResolveNativePrivate(ctx, request(owner, 22))
	if e != nil {
		t.Fatal(e)
	}
	var wakes int
	if e = store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='config'`, machine).Scan(&wakes); e != nil {
		t.Fatal(e)
	}
	_, e = s.UpdatePolicy(ctx, owner, machine, wire.PolicyUpdate{ExpectedGeneration: 2, PersonalAutoEnabled: true})
	if e != nil {
		t.Fatal(e)
	}
	var after int
	if e = store.SQL().QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='config'`, machine).Scan(&after); e != nil || after <= wakes {
		t.Fatalf("the automatic-listing toggle did not wake the host: %d -> %d (%v)", wakes, after, e)
	}
	if _, e = resolver.MachineServiceCurrent(ctx, request(owner, 22), explicit.AccessSessionID, explicit); e != nil {
		t.Fatalf("automatic toggle revoked explicit: %v", e)
	}
	// Default private access covers 80 and 443 as well as 1024 and above; another low port needs an explicit allow.
	snapshot.Generation++
	snapshot.Services = []wire.Port{{Port: 22, AddressFamily: "ipv4"}, {Port: 80, AddressFamily: "ipv4"}, {Port: 443, AddressFamily: "ipv4"}}
	announce()
	for _, port := range []int{80, 443} {
		if _, e = resolver.ResolveNativePrivate(ctx, request(owner, port)); e != nil {
			t.Fatalf("default private access refused port %d: %v", port, e)
		}
	}
	lowPort := snapshot
	lowPort.Generation++
	lowPort.Services = []wire.Port{{Port: 22, AddressFamily: "ipv4"}, {Port: 53, AddressFamily: "ipv4"}}
	if _, e = s.RecordMachineServices(ctx, environment, machine, lowPort, time.Now()); !errors.Is(e, machineservices.ErrDenied) {
		t.Fatalf("an announced low port without an explicit allow was accepted: %v", e)
	}
	// An unrelated service starting advances the announcement generation (for access to a machine's own
	// service, `pb access`'s own listener does). Access to a service that is still announced survives
	// it, and ends when that very service is withdrawn.
	snapshot.Generation++
	snapshot.Services = []wire.Port{{Port: 22, AddressFamily: "ipv4"}, {Port: 8080, AddressFamily: "ipv4"}}
	announce()
	if _, e = resolver.MachineServiceCurrent(ctx, request(owner, 22), explicit.AccessSessionID, explicit); e != nil {
		t.Fatalf("an unrelated service starting ended access to a service still announced: %v", e)
	}
	snapshot.Generation++
	snapshot.Services = []wire.Port{{Port: 8080, AddressFamily: "ipv4"}}
	announce()
	if _, e = resolver.MachineServiceCurrent(ctx, request(owner, 22), explicit.AccessSessionID, explicit); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("a withdrawn service stayed reachable: %v", e)
	}
	snapshot.Generation++
	snapshot.Services = []wire.Port{{Port: 22, AddressFamily: "ipv4"}}
	announce()
	// A changed generation cannot be refreshed with different content; stale boot
	// and signed observation replay cannot extend the current announcement.
	bad := snapshot
	bad.Services = []wire.Port{{Port: 5432, AddressFamily: "ipv4"}}
	if _, e = s.RecordMachineServices(ctx, environment, machine, bad, time.Now()); !errors.Is(e, machineservices.ErrConflict) {
		t.Fatalf("same generation changed set %v", e)
	}
	if _, e = s.RecordMachineServices(ctx, environment, machine, snapshot, time.Now().Add(-31*time.Second)); !errors.Is(e, wire.ErrInvalid) {
		t.Fatalf("signed replay %v", e)
	}
	snapshot.BootID = "boot-112345678901"
	snapshot.StartedAt = now
	announce()
	if _, e = resolver.MachineServiceCurrent(ctx, request(owner, 22), explicit.AccessSessionID, explicit); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("old boot %v", e)
	}
	// Team ownership never inherits personal-auto permission or admin use.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, owner, other)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',1,now()-interval '1 hour',now()+interval '1 hour')`, "ds-billing-"+suffix, team)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, team, machine, owner)
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine, team)
	denied(owner, 5432)
	denied(other, 5432)
	teamstest.SetPrivateAccess(t, store, team, true)
	denied(owner, 5432)
	beforeAudience, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil || beforeAudience.AutomaticDiscoveryEnabled {
		t.Fatalf("ungranted team discovery enabled: %+v %v", beforeAudience, e)
	}
	teamstest.SetMachineAccess(t, store, team, machine, other, "private_access")
	afterAudience, e := s.RuntimePolicy(ctx, environment, machine)
	if e != nil || !afterAudience.AutomaticDiscoveryEnabled || afterAudience.Generation != beforeAudience.Generation+1 {
		t.Fatalf("team audience discovery did not advance: %+v %v", afterAudience, e)
	}
	machinePolicy, e = s.GetPolicy(ctx, owner, machine)
	if e != nil || machinePolicy.Generation != 3 {
		t.Fatalf("audience discovery changed native policy generation: %+v %v", machinePolicy, e)
	}
	snapshot.Generation++
	snapshot.Services = []wire.Port{{Port: 5432, AddressFamily: "ipv4"}}
	snapshot.UDPServices = nil // the browser port that allowed 22 ended when the team took the machine
	announce()
	shared, e := resolver.ResolveNativePrivate(ctx, request(other, 5432))
	if e != nil || shared.AccountID != other || shared.UserID != other {
		t.Fatalf("team caller identity %+v %v", shared, e)
	}
	denied(owner, 5432)
	teamstest.SetMachineAccess(t, store, team, machine, other)
	if _, e = resolver.MachineServiceCurrent(ctx, request(other, 5432), shared.AccessSessionID, shared); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("team revocation %v", e)
	}
	teamstest.SetMachineAccess(t, store, team, machine, other, "private_access")
	shared, e = resolver.ResolveNativePrivate(ctx, request(other, 5432))
	if e != nil {
		t.Fatal(e)
	}
	// The team's own tunnel to the port lets the member in without a rule on the machine, with the team's SSO sign-in.
	teamstest.SetMachineAccess(t, store, team, machine, other)
	denied(other, 5432)
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id) VALUES($1,$2,$1,'active','private',1,'endpoint_'||overlay(overlay(gen_random_uuid()::text placing '4' from 15) placing '8' from 20),'https://'||$1||'.example.test',$3,$2,$4)`, "ds-tunnel-"+suffix, owner, machine, team)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id) VALUES($1,$1,'db',2,'private_tcp','catch_all','tcp','127.0.0.1:5432','not_applicable',1,'active',$2,$2)`, "ds-tunnel-"+suffix, owner)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, team, "ds-tunnel-"+suffix, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, team, other, "ds-tunnel-"+suffix)
	exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, team)
	if _, e = resolver.ResolveNativePrivate(ctx, request(other, 5432)); e != teams.ErrSSORequired {
		t.Fatalf("the team's tunnel with the SSO sign-in due: %v", e)
	}
	// The maker's own private tunnel on a machine: on the team's machine it is the team's, on their own it stays theirs
	// alone, and a sign-in that would not open it is not the reason.
	own := "ds-own-" + suffix
	exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id) VALUES($1,$2,$1,'active','private',1,'endpoint_'||overlay(overlay(gen_random_uuid()::text placing '4' from 15) placing '8' from 20),'https://'||$1||'.example.test',$3,$2)`, own, owner, machine)
	exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id) VALUES($1,$1,'db',2,'private_tcp','catch_all','tcp','127.0.0.1:5434','not_applicable',1,'active',$2,$2)`, own, owner)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'tunnel',$2,$3)`, team, own, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'tunnel',$3,'use',1,true)`, team, other, own)
	if _, e = resolver.ResolveNativePrivate(ctx, request(other, 5434)); e != teams.ErrSSORequired {
		t.Fatalf("a private tunnel on the team's machine with the SSO sign-in due: %v", e)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, machine)
	denied(other, 5434)
	denied(other, 5433) // nothing would let them in there: a due sign-in is not the reason, and no way in
	teamstest.SetMachineAccess(t, store, team, machine, other, "private_access")
	if _, e = resolver.ResolveNativePrivate(ctx, request(other, 5433)); e != teams.ErrSSORequired {
		t.Fatalf("a machine's port with the SSO sign-in due: %v", e)
	}
	// Two more teams both let them in: that is refused as such, and the sign-in for the first would not change it.
	for _, more := range []string{"ds-b-" + suffix, "ds-c-" + suffix} {
		exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, more, owner)
		exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES($1,$2,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, "bw-"+more, more)
		exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, more, owner, other)
		exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, more, machine, owner)
		teamstest.SetPrivateAccess(t, store, more, true)
		teamstest.SetMachineAccess(t, store, more, machine, other, "private_access")
	}
	denied(other, 5433)
	exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=ANY($1)`, []string{"ds-b-" + suffix, "ds-c-" + suffix})
	// A port opened to the team by itself (pb access on an older machine) says it like a tunnel.
	port := "ds-port-" + suffix
	exec(`INSERT INTO paperboat.lazy_access_policies(id,hostname,account_id,environment_id,machine_id,installation_generation,generation,target_scheme,target_address,access_mode,ownership_mode,expires_at) SELECT $1,$1||'.example.test',user_id,environment_id,id,installation_generation,1,'http','127.0.0.1:5435','team','persistent_port',now()+interval '1 hour' FROM paperboat.user_machines WHERE id=$2`, port, machine)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'lazy_policy',$2,$3)`, team, port, owner)
	exec(`INSERT INTO paperboat.team_resource_grants(team_id,account_id,resource_kind,resource_id,permission,generation,active) VALUES($1,$2,'lazy_policy',$3,'use',1,true)`, team, other, port)
	teamstest.SetMachineAccess(t, store, team, machine, other)
	if _, e = resolver.ResolveNativePrivate(ctx, request(other, 5435)); e != teams.ErrSSORequired {
		t.Fatalf("a shared port with the SSO sign-in due: %v", e)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, machine, team)
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now() WHERE team_id=$1 AND account_id=$2`, team, other)
	if shared, e = resolver.ResolveNativePrivate(ctx, request(other, 5432)); e != nil {
		t.Fatalf("the team's tunnel after the SSO sign-in: %v", e)
	}
	if _, e = resolver.MachineServiceCurrent(ctx, request(other, 5432), shared.AccessSessionID, shared); e != nil {
		t.Fatalf("the team's tunnel kept open: %v", e)
	}
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '2 hours' WHERE team_id=$1 AND account_id=$2`, team, other)
	if _, e = resolver.MachineServiceCurrent(ctx, request(other, 5432), shared.AccessSessionID, shared); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("the team's tunnel after the sign-in ran out: %v", e)
	}
	exec(`UPDATE paperboat.teams SET sso_required=false WHERE team_id=$1`, team)
	if shared, e = resolver.ResolveNativePrivate(ctx, request(other, 5432)); e != nil {
		t.Fatal(e)
	}
	exec(`UPDATE paperboat.cli_client_sessions SET state='revoked',revoked_at=now() WHERE id=$1`, other)
	if _, e = resolver.MachineServiceCurrent(ctx, request(other, 5432), shared.AccessSessionID, shared); !errors.Is(e, nativeprivateaccess.ErrDenied) {
		t.Fatalf("caller revocation %v", e)
	}
}
