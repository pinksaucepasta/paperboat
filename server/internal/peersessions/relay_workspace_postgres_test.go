package peersessions

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/shared/capver"
	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

type grantRecorder struct {
	meshTestSigner
	grants     *[]peernetwork.RelayGrant
	candidates *[]peernetwork.RegionalNode
}

func (r grantRecorder) SignRegionalCandidates(set peernetwork.RegionalCandidates) (string, error) {
	if r.candidates != nil {
		*r.candidates = set.Nodes
	}
	return "candidates", nil
}

func (r grantRecorder) SignRelayGrant(grant peernetwork.RelayGrant) (string, error) {
	*r.grants = append(*r.grants, grant)
	return "grant", nil
}

// addTestRelay is a ready relay for the fixture's accounts: Paperboat's when kind is empty, else the workspace's own.
func addTestRelay(t *testing.T, f *basisFixture, name, kind, scope string) string {
	t.Helper()
	id := name + "_" + f.account
	f.exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,tls_spki_sha256,allowed_account_ids)
 VALUES($1,'relays','v1','epoch','relay.example.test',443,444,'ready',true,now()+interval '1 minute',1,'eu','eu-a',ARRAY['relay'],ARRAY['derp_quic'],1,now()+interval '1 minute',now()+interval '1 hour',decode(repeat('ab',32),'hex'),ARRAY[$2,$3])`, id, f.account, f.owner)
	t.Cleanup(func() {
		for _, table := range []string{"selfhost_installations WHERE node_id=$1", "control_tunnel_nodes WHERE id=$1"} {
			_, _ = f.store.SQL().ExecContext(context.Background(), "DELETE FROM paperboat."+table, id)
		}
	})
	if kind != "" {
		f.exec(`INSERT INTO paperboat.selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),sha256(convert_to($1::text,'UTF8')),'encrypted','relay','relay',$2,$3,$1,true)`, id, kind, scope)
	}
	return id
}

// A relay carries only the connections of the workspaces that have it: a team's relay those to the team's machines, a person's relay
// only those of that person, and with "only mine" Paperboat's relay still those of the person's teams. A suspended team's relay carries none.
func TestARelayCarriesOnlyItsWorkspacesConnectionsOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := newBasisFixture(t, ctx, 1, 1, 1)
	own, cli, host := f.endpoints[0], f.endpoints[1], f.hosts[0]
	f.exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, host, f.team)
	var grants []peernetwork.RelayGrant
	f.service.signer = grantRecorder{grants: &grants}
	relay := func(name, kind, scope string) string { return addTestRelay(t, f, name, kind, scope) }
	global, teams, mine, theirs := relay("global", "", ""), relay("team", "team", f.team), relay("mine", "account", f.account), relay("theirs", "account", f.owner)
	n := 0
	// carried is what the endpoint's grants let each relay carry; a relay without a grant is not in it.
	carried := func(endpoint, account string) map[string]string {
		t.Helper()
		grants = nil
		f.service.nodes.entries = nil
		n++
		request := f.request(endpoint)
		request.UserID, request.OperationID = account, fmt.Sprintf("relay_workspace_%s_%d", f.account, n)
		if _, err := f.service.Configuration(ctx, request); err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, grant := range grants {
			if !slices.Contains([]string{global, teams, mine, theirs}, grant.NodeID) {
				continue // another test's relay
			}
			kinds := map[string]bool{}
			for _, m := range grant.Memberships {
				kinds[m.ResourceKind] = true
			}
			out[grant.NodeID] = fmt.Sprint(slices.Sorted(maps.Keys(kinds)))
		}
		return out
	}
	check := func(when string, want map[string]map[string]string) {
		t.Helper()
		for endpoint, expected := range want {
			account := f.account
			if endpoint == host {
				account = f.owner
			}
			if got := carried(endpoint, account); !maps.Equal(got, expected) {
				t.Errorf("%s, %s: %v, want %v", when, endpoint, got, expected)
			}
			for _, node := range []string{global, teams, mine, theirs} {
				var ok bool
				if err := f.store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.relay_eligible_subjects_v1($1,ARRAY[$2,'nobody'],ARRAY[$3,'none']) s WHERE s.endpoint_id=$3)`, node, account, endpoint).Scan(&ok); err != nil {
					t.Fatal(err)
				}
				if _, want := expected[node]; ok != want {
					t.Errorf("%s: %s may stay on %s: %v, want %v", when, endpoint, node, ok, want)
				}
			}
		}
	}
	const network, access, both = "[machine_network]", "[machine_access]", "[machine_access machine_network]"
	check("by default", map[string]map[string]string{
		own:  {global: network, mine: network},
		cli:  {global: both, mine: network, teams: access},
		host: {global: access, teams: access},
	})
	f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'relay','self-hosted-only','{}')`, f.account)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, f.account)
	})
	check("only mine", map[string]map[string]string{
		own:  {mine: network},
		cli:  {global: access, mine: network, teams: access},
		host: {global: access, teams: access},
	})
	f.exec(`UPDATE paperboat.selfhost_pool_policies SET mode='managed-only' WHERE scope_id=$1`, f.account)
	f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
	f.exec(`SELECT paperboat.publish_peer_policy(ARRAY['account:'||$1,'account:'||$2])`, f.account, f.owner)
	if err := f.service.policySync(ctx); err != nil {
		t.Fatal(err)
	}
	check("only Paperboat's, the team suspended", map[string]map[string]string{
		own:  {global: network},
		cli:  {global: network},
		host: {global: "[]"},
	})
}

// A personal machine shared with two teams, whose owner has a relay of their own. Its owner's connections go over the owner's relay and
// each team's over that team's, never the other way round, also where all of them could take another's. The teams' logins find it at their
// team's relay, where it stays connected beside its home. Taken out of a team it leaves that team's relay at once and keeps the rest.
func TestASharedMachineMeetsEachTeamOnTheTeamsRelayOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := newBasisFixture(t, ctx, 1, 1, 1)
	cli, host := f.endpoints[1], f.hosts[0]
	ownersCLI := f.owner + "_cli"
	seedMeshCLI(t, ctx, f.store, f.owner, ownersCLI)

	// a second team of the same owner with somebody else in it
	other, member := f.team+"-b", f.account+"_b"
	f.exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, member)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id=$1`, other)
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.users WHERE id=$1`, member)
	})
	seedMeshCLI(t, ctx, f.store, member, member+"_cli")
	f.exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, other, f.owner)
	f.exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,period_start,period_end) VALUES($1,$2,'active',now()-interval '1 hour',now()+interval '1 hour')`, "billing_"+other, other)
	f.exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, other, f.owner, member)
	f.exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, other, host, f.owner)
	teamstest.SetMachineAccess(t, f.store, other, host, member, "terminal", "exec")

	home, relayA, relayB := addTestRelay(t, f, "home", "account", f.owner), addTestRelay(t, f, "a", "team", f.team), addTestRelay(t, f, "b", "team", other)
	f.exec(`UPDATE paperboat.peer_network_identities SET home_relay=$2 WHERE endpoint_id=$1`, host, home)
	accounts := map[string]string{cli: f.account, host: f.owner, ownersCLI: f.owner, member + "_cli": member}
	name := map[string]string{home: "home", relayA: "a", relayB: "b", cli: "cli-a", ownersCLI: "cli-own", member + "_cli": "cli-b", host: "host"}
	n := 0
	// answer is what one endpoint is told: the relays with what each carries, those it keeps, and where it finds the machine.
	answer := func(endpoint string) (carries map[string]string, keeps []string, finds string) {
		t.Helper()
		var grants []peernetwork.RelayGrant
		var candidates []peernetwork.RegionalNode
		var claims peernetwork.Configuration
		f.service.signer = grantRecorder{meshTestSigner: meshTestSigner{claims: &claims}, grants: &grants, candidates: &candidates}
		f.service.nodes.entries = nil
		n++
		request := f.request(endpoint)
		request.UserID, request.OperationID = accounts[endpoint], fmt.Sprintf("shared_machine_%s_%d", f.account, n)
		request.CapVersion = capver.Version // without one, the answer leaves out where a machine is found
		if endpoint == host {
			request.HomeRelay = home
		}
		if _, err := f.service.Configuration(ctx, request); err != nil {
			t.Fatal(err)
		}
		carries = map[string]string{}
		for _, grant := range grants {
			if name[grant.NodeID] == "" {
				continue // another test's relay
			}
			kinds := map[string]bool{}
			for _, m := range grant.Memberships {
				kinds[m.ResourceKind] = true
			}
			carries[name[grant.NodeID]] = fmt.Sprint(slices.Sorted(maps.Keys(kinds)))
		}
		for _, c := range candidates {
			if c.Keep {
				keeps = append(keeps, name[c.NodeID])
				if !c.Partial {
					t.Errorf("%s keeps %s, which its own connections use as well", name[endpoint], name[c.NodeID])
				}
			}
		}
		slices.Sort(keeps)
		for _, p := range claims.Peers {
			if p.Identity.EndpointID == host {
				finds = name[p.HomeRelay]
			}
		}
		return carries, keeps, finds
	}
	stays := func(relay string) (stays bool) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM paperboat.relay_eligible_subjects_v1($1,ARRAY[$2],ARRAY[$3]))`, relay, f.owner, host).Scan(&stays); err != nil {
			t.Fatal(err)
		}
		return stays
	}
	check := func(when, endpoint string, carries map[string]string, keeps []string, finds string) {
		t.Helper()
		gotCarries, gotKeeps, gotFinds := answer(endpoint)
		if !maps.Equal(gotCarries, carries) || !slices.Equal(gotKeeps, keeps) || gotFinds != finds {
			t.Errorf("%s, %s: relays carry %v, keeps %v, finds the machine at %q; want %v, %v, %q", when, name[endpoint], gotCarries, gotKeeps, gotFinds, carries, keeps, finds)
		}
	}
	const network, access = "[machine_network]", "[machine_access]"
	check("shared with both", host, map[string]string{"home": network, "a": access, "b": access}, []string{"a", "b"}, "")
	check("shared with both", cli, map[string]string{"a": access}, nil, "a")
	check("shared with both", member+"_cli", map[string]string{"b": access}, nil, "b")
	// The owner is in both teams, and still reaches the own machine over the own relay alone.
	check("shared with both", ownersCLI, map[string]string{"home": network, "a": "[]", "b": "[]"}, nil, "home")
	if !stays(home) || !stays(relayA) || !stays(relayB) {
		t.Errorf("the machine may stay on home %v, a %v, b %v", stays(home), stays(relayA), stays(relayB))
	}

	f.exec(`UPDATE paperboat.team_resource_bindings SET active=false,generation=generation+1 WHERE team_id=$1 AND resource_id=$2`, f.team, host)
	if err := f.service.policySync(ctx); err != nil {
		t.Fatal(err)
	}
	if stays(relayA) || !stays(relayB) || !stays(home) {
		t.Errorf("out of team a the machine may stay on home %v, a %v, b %v", stays(home), stays(relayA), stays(relayB))
	}
	check("out of team a", host, map[string]string{"home": network, "b": access}, []string{"b"}, "")
	check("out of team a", cli, map[string]string{"a": "[]"}, nil, "")
	check("out of team a", member+"_cli", map[string]string{"b": access}, nil, "b")
}
