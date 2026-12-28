package peersessions

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/peernetwork"
)

type grantRecorder struct {
	meshTestSigner
	grants *[]peernetwork.RelayGrant
}

func (r grantRecorder) SignRelayGrant(grant peernetwork.RelayGrant) (string, error) {
	*r.grants = append(*r.grants, grant)
	return "grant", nil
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
	relay := func(name, kind, scope string) string {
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
		cli:  {global: both, mine: both, teams: access},
		host: {global: access, teams: access},
	})
	f.exec(`INSERT INTO paperboat.selfhost_pool_policies(scope_kind,scope_id,capability,mode,installation_ids) VALUES('account',$1,'relay','self-hosted-only','{}')`, f.account)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.selfhost_pool_policies WHERE scope_id=$1`, f.account)
	})
	check("only mine", map[string]map[string]string{
		own:  {mine: network},
		cli:  {global: access, mine: both, teams: access},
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
