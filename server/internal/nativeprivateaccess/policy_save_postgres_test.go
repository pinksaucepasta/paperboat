package nativeprivateaccess

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A saved policy ends the private access sessions of its team. The relays drop what the two computers of a session hold only
// when its person lost the right (migration 1410): a save that changed nothing for them cut their open terminals.
func TestAPolicySaveFencesOnlyWhoLosesARightPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s := fmt.Sprint(time.Now().UnixNano())
	owner, keeps, loses := "ps-owner-"+s, "ps-keeps-"+s, "ps-loses-"+s
	team, machine := "ps-team-"+s, "ps-m-"+s
	nas, network := "pn_nas"+s, "pn_net"+s
	accounts := []string{owner, keeps, loses}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, accounts)
	exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at)
 SELECT u,u,u,'x','desktop','linux',ARRAY['machines:connect'],'active',now(),now() FROM unnest($1::text[]) u`, accounts)
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('bw-'||$1,$1,'active','team-pro',3,now()-interval '1 hour',now()+interval '1 hour')`, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true),($1,$4,1,'member',true)`, team, owner, keeps, loses)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation,owner_team_id) VALUES($1,$2,$1,'gateway','linux','amd64','/w','online','occupied',true,1,$3)`, machine, owner, team)
	exec(`INSERT INTO paperboat.machine_service_snapshots(machine_id,installation_generation,boot_id,started_at,generation,services,expires_at,updated_at) VALUES($1,1,'boot-012345678901',now(),1,'[]'::jsonb,now()+interval '1 hour',now())`, machine)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3) ON CONFLICT DO NOTHING`, team, machine, owner)
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_team_id,name,machine_id,created_by,kind,target,address) VALUES($1,'machine',$5,'nas',$3,$4,'host','192.168.1.10','127.100.128.1'),($2,'machine',$5,'office',$3,$4,'subnet','10.1.0.0/24',NULL)`, nas, network, machine, owner, team)
	// What the relays and the computers' configuration are fenced by, one row for each login and the machine.
	exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
 SELECT sha256(convert_to('q'||e,'UTF8')),u,e,r,1,1,decode(repeat('00',200),'hex'),sha256(convert_to('k'||e,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('s'||e,'UTF8'))
 FROM (SELECT u,u AS e,'cli' AS r FROM unnest($1::text[]) u UNION ALL SELECT $2,$3,'machine') v`, accounts, owner, machine)
	exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
 SELECT u,e,r,m,1,CASE WHEN m IS NULL THEN 0 ELSE 1 END,1,sha256(convert_to(e,'UTF8')),sha256(convert_to('q'||e,'UTF8')),('fd7a:115c:a1e0::'::inet+nextval('paperboat.peer_network_virtual_address_seq')),now(),now()
 FROM (SELECT u,u AS e,'cli' AS r,NULL::text AS m FROM unnest($1::text[]) u UNION ALL SELECT $2,$3,'machine',$3) v`, accounts, owner, machine)
	t.Cleanup(func() {
		c, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		for _, q := range []string{`DELETE FROM paperboat.native_usage_authorities WHERE machine_id=$1`, `DELETE FROM paperboat.user_machine_access_sessions WHERE user_machine_id=$1`,
			`DELETE FROM paperboat.team_resource_bindings WHERE resource_id=$1`, `DELETE FROM paperboat.machine_port_names WHERE machine_id=$1`,
			`DELETE FROM paperboat.machine_service_snapshots WHERE machine_id=$1`, `DELETE FROM paperboat.user_machines WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(c, q, machine)
		}
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.cli_client_sessions WHERE user_id=ANY($1)`, accounts)
		_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=ANY($1)`, accounts)
	})

	service, saves := teams.NewService(store), 0
	allow := func(account, target string) string {
		return `{"src": ["user:` + account + `@example.test"], "dst": ["` + target + `"], "allow": ["private_access"]}`
	}
	save := func(rules ...string) func() {
		return func() {
			t.Helper()
			saves++
			current, err := service.Policy(ctx, owner, team, 0)
			if err != nil {
				t.Fatal(err)
			}
			request := teams.PolicySaveRequest{ExpectedVersion: current.Version,
				Policy: fmt.Sprintf(`{"allow_private_access": true, "tags": {"tag:save-%d": []}, "rules": [%s]}`, saves, strings.Join(rules, ","))}
			_, err = service.SavePolicy(ctx, owner, team, request)
			var unconfirmed *teams.PolicyUnconfirmedError
			if errors.As(err, &unconfirmed) {
				request.Confirm = unconfirmed.Confirm
				_, err = service.SavePolicy(ctx, owner, team, request)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	resolver, err := NewSQLResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	open := func(account, service, address string) (string, error) {
		_, port, _ := net.SplitHostPort(address)
		target, err := resolver.ResolveNativePrivate(ctx, Request{AccountID: account, UserID: account, CLIClientSessionID: account, OperationID: "ps-" + account,
			ResourceKind: "machine_lan_service", ResourceID: machine, RouteID: "tcp:" + port, Protocol: "tcp", ServiceID: service, TargetAddress: address})
		return target.AccessSessionID, err
	}
	type generations struct{ config, relay int64 }
	read := func(endpoint string) (g generations) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT config_generation,relay_revocation_generation FROM paperboat.peer_network_identities WHERE endpoint_id=$1`, endpoint).Scan(&g.config, &g.relay); err != nil {
			t.Fatal(err)
		}
		return g
	}
	// change runs do while each of people has a connection to address open, and checks that it ends every session, moves the
	// configuration of their logins and the machine, and fences exactly the named ones.
	change := func(name, service, address string, people []string, do func(), fenced ...string) {
		t.Helper()
		sessions, before := map[string]string{}, map[string]generations{}
		for _, account := range people {
			if sessions[account], err = open(account, service, address); err != nil {
				t.Fatalf("%s: %s opens %s: %v", name, account, address, err)
			}
		}
		for _, endpoint := range append([]string{machine}, people...) {
			before[endpoint] = read(endpoint)
		}
		do()
		cut := map[string]bool{}
		for _, endpoint := range fenced {
			cut[endpoint] = true
		}
		for account, session := range sessions {
			want := "policy_renewed"
			if cut[account] {
				want = "machine_permission_revoked"
			}
			var state, reason string
			if err := store.SQL().QueryRowContext(ctx, `SELECT state,coalesce(revocation_reason,'') FROM paperboat.user_machine_access_sessions WHERE id=$1`, session).Scan(&state, &reason); err != nil || state != "revoked" || reason != want {
				t.Errorf("%s: %s's session is %s %q, %v; want revoked %q", name, account, state, reason, err, want)
			}
		}
		for endpoint, was := range before {
			now := read(endpoint)
			if now.config <= was.config || (now.relay > was.config) != cut[endpoint] || !cut[endpoint] && now.relay != was.relay {
				t.Errorf("%s: %s went from %+v to %+v, want its configuration moved and fenced=%v", name, endpoint, was, now, cut[endpoint])
			}
		}
	}

	both := []string{keeps, loses}
	nasRule := func(account string) string { return allow(account, "service:gateway/nas") }
	save(nasRule(keeps), nasRule(loses))()
	change("a save that changes nothing for them", nas, "192.168.1.10:80", both, save(nasRule(keeps), nasRule(loses)))
	change("a save that takes one person's right", nas, "192.168.1.10:80", both, save(nasRule(keeps)), loses, machine)
	if _, err := open(loses, nas, "192.168.1.10:80"); !errors.Is(err, ErrDenied) {
		t.Errorf("who lost the right opens it again: %v", err)
	}
	change("a save that takes the only right", nas, "192.168.1.10:80", []string{keeps}, save(), keeps, machine)

	// The session of a network does not say to which address it went.
	address := func(ip string) string { return allow(keeps, "service:gateway/office/"+ip) }
	save(address("10.1.0.7"))()
	change("a rule moved to another address of a network", network, "10.1.0.7:80", []string{keeps}, save(address("10.1.0.8")), keeps, machine)
	if _, err := open(keeps, network, "10.1.0.7:80"); !errors.Is(err, ErrDenied) {
		t.Errorf("the address whose rule moved away: %v", err)
	}
	if _, err := open(keeps, network, "10.1.0.8:80"); err != nil {
		t.Errorf("the address the rule moved to: %v", err)
	}

	save(nasRule(keeps), nasRule(loses))()
	change("a member removed", nas, "192.168.1.10:80", []string{loses}, func() {
		if err := store.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := teams.Lock(ctx, tx); err != nil {
				return err
			}
			return teams.RemoveMemberTx(ctx, tx, team, loses)
		}); err != nil {
			t.Fatal(err)
		}
	}, loses, machine)
	change("the machine taken out of the team", nas, "192.168.1.10:80", []string{keeps}, func() {
		exec(`UPDATE paperboat.team_resource_bindings SET active=false,generation=generation+1 WHERE resource_kind='machine' AND resource_id=$1`, machine)
	}, keeps, machine)
}
