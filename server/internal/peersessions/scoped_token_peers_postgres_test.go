package peersessions

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
)

// The peer configuration of a pb session made from a scoped API token names only the machines the scope covers, the one
// it signed in on, and none of another workspace; the ids and keys of every other machine are not the token's to know.
func TestScopedTokenConfigurationNamesOnlyItsPeersOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store := openMeshTestStore(t, ctx)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	s := fmt.Sprint(time.Now().UnixNano())
	user, other, team := "stp_user_"+s, "stp_other_"+s, "stp-team-"+s
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT u,u,u||'@example.test','active' FROM unnest($1::text[]) u`, []string{user, other})
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=ANY($1)`, []string{user, other})
	})
	seedMeshMachines(t, ctx, store, user, 0, 4)
	seedMeshMachines(t, ctx, store, other, 0, 0)
	machine := func(n int) string { return fmt.Sprintf("%s_m_%d", user, n) }
	host := other + "_m_0"
	// The team has the other account's machine, which the user may use, and the user's machine 4.
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, other)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,period_start,period_end) VALUES($1,$2,'active',now()-interval '1 hour',now()+interval '1 hour')`, "billing_"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, team, other, user)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3),($1,'machine',$4,$5)`, team, host, other, machine(4), user)
	teamstest.SetMachineAccess(t, store, team, host, user, "terminal", "exec")
	service := "pn_" + s
	exec(`INSERT INTO paperboat.machine_port_names(id,scope,owner_account_id,name,port,machine_id,created_by) VALUES($1,'machine',$3,'web',8080,$2,$3)`, service, machine(2), user)

	network, err := NewNetworkService(store, meshTestSigner{}, "https://issuer.example.test")
	if err != nil {
		t.Fatal(err)
	}
	usePolicyCache(t, network, store)
	peers := func(cli string) string {
		t.Helper()
		if err := network.policySync(ctx); err != nil {
			t.Fatal(err)
		}
		in := NetworkConfigRequest{OperationID: "stp_" + cli, UserID: user, EndpointID: cli, Authority: AuthorityUntilRevoked}
		if _, err := network.Configuration(ctx, in); err != nil {
			t.Fatalf("%s: %v", cli, err)
		}
		now := time.Now().UTC()
		doc, err := network.buildPolicy(ctx, network.store.SQL(), in, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		if doc.validUntil.Before(now.Add(maxPolicyAge - meshMaxAge)) {
			t.Errorf("%s: the document holds %v; a scope's services change with a notification", cli, doc.validUntil.Sub(now))
		}
		var names []string
		for _, p := range doc.peers {
			if p.Identity.Role == "cli" {
				names = append(names, strings.TrimSuffix(strings.TrimPrefix(p.Identity.EndpointID, "stp_cli_"), "_"+s))
				continue
			}
			names = append(names, strings.TrimPrefix(strings.TrimPrefix(p.Identity.EndpointID, user+"_"), other+"_m_0"))
			if p.Identity.EndpointID == host {
				names[len(names)-1] = "host"
			}
		}
		slices.Sort(names)
		return strings.Join(names, " ")
	}
	type rule struct{ kind, target, action string }
	session := func(name, team string, signedInOn any, rules ...rule) (cli, token string) {
		t.Helper()
		cli, token = "stp_cli_"+name+"_"+s, "apitok_"+name+"_"+s
		var tokenTeam, scope any
		if team != "" {
			tokenTeam = team
		}
		if len(rules) > 0 {
			scope = `[{"dst":["machine:*"],"allow":["exec"]}]` // the rules below are what is enforced
		}
		exec(`INSERT INTO paperboat.api_tokens(id,account_id,team_id,name,secret_hash,scope,expires_at) VALUES($1,$2,$3,$4,sha256(convert_to($1,'UTF8')),$5::jsonb,now()+interval '1 day')`, token, user, tokenTeam, name, scope)
		for i, r := range rules {
			exec(`INSERT INTO paperboat.api_token_scope_rules(token_id,entry,target_kind,target_id,action,ports) VALUES($1,$2,$3,$4,$5,'[1,65535]')`, token, i, r.kind, r.target, r.action)
		}
		exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,api_token_id,user_machine_id) VALUES($1,$2,$1,'t','server','test',ARRAY['machines:connect'],'active',now(),now(),$3,$4)`, cli, user, token, signedInOn)
		exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key)
VALUES(sha256(convert_to($1,'UTF8')),$2,$1,'cli',1,1,decode(repeat('00',200),'hex'),sha256(convert_to('key'||$1,'UTF8')),now()-interval '1 minute',now()+interval '1 day','key',sha256(convert_to('key'||$1,'UTF8')))`, cli, user)
		exec(`INSERT INTO paperboat.peer_network_identities(user_id,endpoint_id,role,machine_id,endpoint_generation,machine_generation,key_generation,wireguard_public_key,disco_public_key,quic_certificate_fingerprint,virtual_address,created_at,updated_at)
VALUES($2,$1,'cli',NULL,1,0,1,sha256(convert_to('key'||$1,'UTF8')),sha256(convert_to('disco'||$1,'UTF8')),sha256(convert_to($1,'UTF8')),('fd7a:115c:a1e0::'::inet + nextval('paperboat.peer_network_virtual_address_seq')),now(),now())`, cli, user)
		return cli, token
	}
	want := func(name, cli, expected string) {
		t.Helper()
		if got := peers(cli); got != expected {
			t.Errorf("%s: peers %q, want %q", name, got, expected)
		}
	}
	all, _ := session("all", "", nil)
	want("an unscoped token", all, "host m_0 m_1 m_2 m_3 m_4")
	one, oneToken := session("one", "", machine(3), rule{"machine", machine(1), "exec"}, rule{"service", service, "private_access"})
	want("a machine, a service's machine and the machine signed in on", one, "m_1 m_2 m_3")
	every, _ := session("every", "", nil, rule{"all_machines", "", "exec"})
	want("every machine of the personal workspace", every, "m_0 m_1 m_2 m_3 m_4")
	shared, _ := session("shared", team, nil, rule{"all_machines", "", "exec"})
	want("a team's token: no personal machine that is not in the team", shared, "m_4")
	teamwide, _ := session("teamwide", team, nil)
	want("a team's token without a scope: no personal machine that is not in the team", teamwide, "m_4")
	// The other way round: a machine lists the sessions that list it, and is told of no other token's session.
	want("machine 0", machine(0), "all every m_1 m_2 m_3 m_4")
	want("a machine a scope names", machine(1), "all every m_0 m_2 m_3 m_4 one")
	want("a machine whose service a scope names", machine(2), "all every m_0 m_1 m_3 m_4 one")
	want("the machine signed in on", machine(3), "all every m_0 m_1 m_2 m_4 one")
	want("a machine of the token's team", machine(4), "all every m_0 m_1 m_2 m_3 shared teamwide")
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, machine(0), user)
	want("a team's token once another machine joins the team", teamwide, "m_0 m_4")
	want("the machine that joined", machine(0), "all every m_1 m_2 m_3 m_4 shared teamwide")
	exec(`DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_id=$2`, team, machine(0))
	want("a team's token once that machine leaves the team", teamwide, "m_4")
	// A session opened under the scope brings its machine, also one of another account.
	exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,helper_file_session_id,operation_id,expires_at,team_id,capabilities)
VALUES('control_plane_signed',$1,$2,$3,$4,$5,'https://m.example.test',$1||'_t',$1||'_f',$1||'_op',now()+interval '10 minutes',$6,ARRAY['exec'])`, "session_"+s, host, user, other+"_env_0", shared, team)
	want("a team's token with an open exec", shared, "host m_4")
	exec(`DELETE FROM paperboat.machine_port_names WHERE id=$1`, service)
	want("the service is gone", one, "m_1 m_3")
	want("its machine no longer lists the session", machine(2), "all every m_0 m_1 m_3 m_4")
	exec(`UPDATE paperboat.api_tokens SET revoked_at=now(),revoked_by=account_id WHERE id=$1`, oneToken)
	want("revoked: the scope covers nothing", one, "m_3")
}
