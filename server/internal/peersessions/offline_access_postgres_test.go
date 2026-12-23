package peersessions

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	wire "github.com/pinksaucepasta/paperboat/shared/peeridentity"
)

// F21-11 (PLAN 3b offline-capable authority): a host's document carries, for a daemon that asks for
// AuthorityUntilRevoked, one machine_access "accept" scope per capability each peer's account may start on it, and
// those scopes equal the online descriptor decision (machine_capability_allowed) for every (account, capability).
// Its mesh scopes are until revoked (expires_at 0, F21-01). A daemon that does not ask gets the earlier shape.
func TestOfflineSessionRightsEqualTheDescriptorDecisionOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL DSN required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	ctx := t.Context()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, member, outsider := "offline_owner_"+suffix, "offline_member_"+suffix, "offline_outsider_"+suffix
	previewMember, shellMember := "offline_preview_"+suffix, "offline_shell_"+suffix
	revokedMember, suspendedMember := "offline_revoked_"+suffix, "offline_suspended_"+suffix
	host, team := "offline_host_"+suffix, "offline-team-"+suffix
	_, signer, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := mint.New([]mint.Key{{ID: "offline-access", PrivateKey: signer}}, "offline-access", mint.MaxProofTTL)
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewNetworkService(store, provider, "https://api.example.test")
	if err != nil {
		t.Fatal(err)
	}
	usePolicyCache(t, service, store)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{owner, member, outsider, revokedMember, suspendedMember, previewMember, shellMember} {
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, account)
	}
	exec(`INSERT INTO paperboat.control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, "env_"+host, owner)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, host, owner, "env_"+host)
	exec(`SELECT paperboat.ensure_machine_address_leases((SELECT user_id FROM paperboat.user_machines WHERE id=$1), ARRAY[$1]::text[])`, host)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,period_start,period_end) VALUES($1,$2,'active',now()-interval '1 hour',now()+interval '1 hour')`, "billing_"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true),($1,$4,1,'member',true),($1,$5,1,'member',true),($1,$6,1,'member',true),($1,$7,1,'member',true)`, team, owner, member, revokedMember, suspendedMember, previewMember, shellMember)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account) VALUES($1,'machine',$2,$3)`, team, host, owner)
	for _, account := range []string{member, revokedMember, suspendedMember} {
		teamstest.SetMachineAccess(t, store, team, host, account, "terminal")
	}
	// preview_manage is the machine capability nearest to inspecting; it must not confer the offline inspector right.
	teamstest.SetMachineAccess(t, store, team, host, previewMember, "preview_manage")
	// exec and managed_ssh are what a shared machine is used for from a CLI (pb exec, pb ssh).
	teamstest.SetMachineAccess(t, store, team, host, shellMember, "exec", "managed_ssh")

	register := func(account, endpoint string, role wire.Role) {
		name := map[wire.Role]string{wire.RoleCLI: "cli", wire.RoleMachine: "machine"}[role]
		t.Helper()
		_, _, quic := networkEndpointTLS(t, endpoint, now)
		certificate, fingerprint := networkCertificateWithKeys(t, signer, account, role, endpoint, 1, 1, quic, now, now.Add(time.Hour))
		exec(`INSERT INTO paperboat.peer_endpoint_certificates(fingerprint,user_id,endpoint_id,role,generation,serial,certificate,quic_public_key,issued_at,expires_at,key_id,signer_public_key) VALUES($1,$2,$3,$4,1,1,$5,$6,$7,$8,'offline-access',$9)`, fingerprint[:], account, endpoint, name, certificate, quic[:], now, now.Add(time.Hour), signer.Public().(ed25519.PublicKey))
		private, public := networkX25519Key(t)
		request := NetworkRegistration{OperationID: "register_" + endpoint, UserID: account, EndpointID: endpoint, Role: name, EndpointGeneration: 1, WireGuardPublicKey: public, DiscoPublicKey: networkDiscoPublic(t, private), QUICCertificateFingerprint: fingerprint[:]}
		if role == wire.RoleMachine {
			request.MachineID, request.MachineGeneration = endpoint, 1
		}
		if _, err := service.Register(ctx, request); err != nil {
			t.Fatal(err)
		}
	}
	// An eligible relay: the configuration carries relay grants, which embed the peers' scopes.
	relayNode := "offline_relay_" + suffix
	exec(`INSERT INTO paperboat.control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,state,ready,last_heartbeat_at,node_generation,region,failure_domain,roles,transports,capacity_used,capacity_observed_at,registry_expires_at,allowed_account_ids)
 VALUES($1,'offline','v1','epoch','relay.example.test',443,444,'ready',true,now(),1,'hel','hel-a',ARRAY['relay'],ARRAY['derp_quic'],1,now(),now()+interval '1 hour',ARRAY[$2,$3,$4])`, relayNode, owner, member, shellMember)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.control_tunnel_nodes WHERE id=$1`, relayNode)
	})
	register(owner, host, wire.RoleMachine)
	clis := map[string]string{}
	for _, account := range []string{owner, member, outsider, revokedMember, suspendedMember, shellMember} {
		cli := "offline_cli_" + account
		clis[cli] = account
		exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'offline test','desktop','test',ARRAY['machines:connect'],'active',$3,$3)`, cli, account, now)
		register(account, cli, wire.RoleCLI)
	}

	// scopes returns peer endpoint -> sorted offline capabilities, and the mesh scopes' expiries, of one document.
	read := func(authority string) (map[string][]string, []float64) {
		t.Helper()
		result, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "configuration_" + suffix + authority + fmt.Sprint(time.Now().UnixNano()), UserID: owner, EndpointID: host, Authority: authority})
		if err != nil {
			t.Fatal(err)
		}
		// The relay grants were signed (mint refuses a scope without an expiry): until-revoked scopes end with the grant.
		if len(result.RelayGrants) == 0 {
			t.Fatalf("authority %q: no relay grants", authority)
		}
		offline, mesh := map[string][]string{}, []float64{}
		for _, raw := range networkClaims(t, result.Configuration)["peers"].([]any) {
			peer := raw.(map[string]any)
			endpoint := peer["identity"].(map[string]any)["endpoint_id"].(string)
			for _, rawScope := range peer["scopes"].([]any) {
				scope := rawScope.(map[string]any)
				switch {
				case scope["resource_kind"] == "machine_access" && scope["resource_id"] == host:
					if scope["direction"] != "accept" || scope["expires_at"].(float64) != 0 || scope["resource_generation"].(float64) < 1 {
						t.Fatalf("offline scope shape: %v", scope)
					}
					offline[endpoint] = append(offline[endpoint], scope["capability"].(string))
				case scope["resource_kind"] == "machine_network":
					mesh = append(mesh, scope["expires_at"].(float64))
				}
			}
			slices.Sort(offline[endpoint])
		}
		return offline, mesh
	}

	// The member's CLI document names the host with dial scopes for what the member may start there, held until
	// revoked: SSH to a team machine makes no control-plane request, so no access session puts the host in it.
	cliHostScopes := func(account, authority string) []string {
		t.Helper()
		result, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "cli_configuration_" + suffix + account + authority, UserID: account, EndpointID: "offline_cli_" + account, Authority: authority})
		if err != nil {
			t.Fatal(err)
		}
		var capabilities []string
		for _, raw := range networkClaims(t, result.Configuration)["peers"].([]any) {
			peer := raw.(map[string]any)
			if peer["identity"].(map[string]any)["endpoint_id"] != host {
				continue
			}
			for _, rawScope := range peer["scopes"].([]any) {
				scope := rawScope.(map[string]any)
				if scope["resource_kind"] == "machine_access" && scope["resource_id"] == host {
					if scope["direction"] != "dial" || scope["expires_at"].(float64) != 0 {
						t.Fatalf("CLI scope shape: %v", scope)
					}
					capabilities = append(capabilities, scope["capability"].(string))
				}
			}
		}
		slices.Sort(capabilities)
		return capabilities
	}
	if got := cliHostScopes(member, AuthorityUntilRevoked); !slices.Equal(got, []string{"terminal"}) {
		t.Errorf("member granted terminal only: its CLI document has host scopes %v, want [terminal]", got)
	}
	if got := cliHostScopes(shellMember, AuthorityUntilRevoked); !slices.Equal(got, []string{"exec", "managed_ssh"}) {
		t.Errorf("member granted exec and managed_ssh: its CLI document has host scopes %v, want [exec managed_ssh]", got)
	}
	if got := cliHostScopes(member, ""); len(got) != 0 {
		t.Errorf("a daemon that does not ask for until-revoked got host scopes %v", got)
	}
	if got := cliHostScopes(outsider, AuthorityUntilRevoked); len(got) != 0 {
		t.Errorf("an account without access has host scopes %v in its CLI document", got)
	}
	// A team-owned machine enrolled by the owner's own account is in no personal mesh (owner_team_id is set), so the
	// owner's CLI document must name it the way a member's does: the first pb ssh of a new session found no peer
	// ('could not reach') until an exec had created an access session.
	teamstest.SetMachineAccess(t, store, team, host, owner, "managed_ssh")
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, host, team)
	if got := cliHostScopes(owner, AuthorityUntilRevoked); !slices.Contains(got, "managed_ssh") {
		t.Errorf("owner of a team-owned machine it enrolled: its CLI document has host scopes %v, want managed_ssh among them", got)
	}
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
	teamstest.SetMachineAccess(t, store, team, host, owner)

	// The owner's busy endpoints (a fleet of daemons, all used just now) do not crowd a member out of the host's
	// document: at a 32-endpoint cut the member's pb ssh to the team machine was refused (scope_rejected).
	for i := range 40 {
		cli := fmt.Sprintf("offline_busy_%d_%s", i, suffix)
		exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,last_used_at) VALUES($1,$2,$1,'busy','desktop','test',ARRAY['machines:connect'],'active',$3,$3,now())`, cli, owner, now)
		register(owner, cli, wire.RoleCLI)
	}
	loadsBefore := bindingLoads.Load()
	offline, mesh := read(AuthorityUntilRevoked)
	// The owner's 41 CLI endpoints come from the account's mesh in one query; only other accounts' endpoints (the
	// members') and the host itself are loaded one by one.
	if loads := bindingLoads.Load() - loadsBefore; loads > 15 {
		t.Errorf("the host's document loaded %d peer bindings one by one for 41+ CLI endpoints, want a handful (N+1)", loads)
	}
	if got := offline["offline_cli_"+shellMember]; !slices.Equal(got, []string{"exec", "managed_ssh"}) {
		t.Errorf("member behind 40 busy owner endpoints: host offline scopes %v, want [exec managed_ssh]", got)
	}
	// At the bound every account keeps a share: the owner's 41 endpoints, all newer than the others' (never used), take
	// one slot each round, not every slot (member, shellMember and the others lost theirs to a plain newest-first cut).
	defer func(limit int) { maximumOfflinePeers = limit }(maximumOfflinePeers)
	maximumOfflinePeers = 5
	crowded, _ := read(AuthorityUntilRevoked)
	if got := crowded["offline_cli_"+shellMember]; !slices.Equal(got, []string{"exec", "managed_ssh"}) {
		t.Errorf("member behind a busy owner at the bound: host offline scopes %v, want [exec managed_ssh]", got)
	}
	if got := crowded["offline_cli_"+member]; !slices.Equal(got, []string{"terminal"}) {
		t.Errorf("member behind a busy owner at the bound: host offline scopes %v, want [terminal]", got)
	}
	maximumOfflinePeers = 400
	for cli, account := range clis {
		var want []string
		for _, c := range offlineCapabilities {
			if slices.Contains(offlineOwnerOnly, c[1]) && account != owner {
				continue // a team grant never confers it offline
			}
			var allowed bool
			if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.machine_capability_allowed($1,$2,$3)`, account, host, c[0]).Scan(&allowed); err != nil {
				t.Fatal(err)
			}
			if allowed {
				want = append(want, c[1])
			}
		}
		slices.Sort(want)
		if !slices.Equal(offline[cli], want) {
			t.Errorf("%s (%s): offline scopes %v, descriptor decision %v", cli, account, offline[cli], want)
		}
	}
	if len(offline["offline_cli_"+member]) != 1 || offline["offline_cli_"+member][0] != "terminal" {
		t.Errorf("member granted terminal only has %v", offline["offline_cli_"+member])
	}
	if !slices.Contains(offline["offline_cli_"+owner], "inspector") {
		t.Errorf("the host's own account lacks the inspector right: %v", offline["offline_cli_"+owner])
	}
	if got := offline["offline_cli_"+previewMember]; len(got) != 0 {
		t.Errorf("a team member granted preview_manage got offline scopes %v, want none (inspect is decided per resource)", got)
	}
	if len(offline["offline_cli_"+outsider]) != 0 {
		t.Errorf("an account without access has offline scopes %v", offline["offline_cli_"+outsider])
	}
	if len(mesh) == 0 || slices.ContainsFunc(mesh, func(expiry float64) bool { return expiry != 0 }) {
		t.Errorf("mesh scopes for an until-revoked daemon %v, want all 0", mesh)
	}

	// relayMemberships returns the machine_access memberships of the signed relay grants of one endpoint's document
	// (PLAN 3b "Relay pair authorization by membership": a grant names resources, not peers).
	relayMemberships := func(account, endpoint string) []map[string]any {
		t.Helper()
		result, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "grants_" + suffix + endpoint + fmt.Sprint(time.Now().UnixNano()), UserID: account, EndpointID: endpoint, Authority: AuthorityUntilRevoked})
		if err != nil {
			t.Fatal(err)
		}
		var out []map[string]any
		for _, grant := range result.RelayGrants {
			members, _ := networkClaims(t, grant)["memberships"].([]any)
			for _, raw := range members {
				if m := raw.(map[string]any); m["resource_kind"] == "machine_access" && m["resource_id"] == host {
					out = append(out, m)
				}
			}
		}
		return out
	}
	// pairs requires every membership of one side to have the relay's reciprocal on the host: same resource,
	// capability and generation, opposite direction, both with a grant expiry.
	pairs := func(name string, side, hostSide []map[string]any, direction string) {
		t.Helper()
		if len(side) == 0 {
			t.Fatalf("%s: no relay membership for the host", name)
		}
		for _, scope := range side {
			if scope["direction"] != direction || scope["expires_at"].(float64) <= 0 || !slices.ContainsFunc(hostSide, func(other map[string]any) bool {
				return other["direction"] != direction && other["capability"] == scope["capability"] && other["resource_generation"] == scope["resource_generation"] && other["expires_at"].(float64) > 0
			}) {
				t.Fatalf("%s: membership %v has no reciprocal among the host's %v", name, scope, hostSide)
			}
		}
	}
	// F5-10: a team member's relayed path to a NAT'd shared host needs both relay grants to hold the pair. The standing
	// machine_access scopes (expires_at 0 in the documents) ride in them with the grant expiry, in opposite directions
	// at one generation, for the relay capabilities the member holds; inspector is no relay capability.
	hostGrants := relayMemberships(owner, host)
	for _, account := range []string{member, shellMember} {
		pairs(account, relayMemberships(account, "offline_cli_"+account), hostGrants, "dial")
	}

	// FIX-TEAMREACH (prod 11-16): the owner of a team-owned machine, a member of its team, dialled it from its CLI and
	// the host never answered. The host's accept scopes carried the owner's personal policy version (116), the CLI's
	// dial scopes the team's (17), and the relay pairs scopes only at one generation, so it dropped every packet.
	exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1000,'{}','sha256:test')
 ON CONFLICT (owner_account) WHERE owner_account IS NOT NULL DO UPDATE SET version=1000`, owner)
	teamstest.SetMachineAccess(t, store, team, host, owner, "exec")
	exec(`UPDATE paperboat.user_machines SET owner_team_id=$2 WHERE id=$1`, host, team)
	pairs("owner of a team-owned host", relayMemberships(owner, "offline_cli_"+owner), relayMemberships(owner, host), "dial")
	exec(`UPDATE paperboat.user_machines SET owner_team_id=NULL WHERE id=$1`, host)
	teamstest.SetMachineAccess(t, store, team, host, owner)

	// Each refusal uses its own member: disabling an account or suspending a team also fires revoke triggers.
	for _, account := range []string{member, revokedMember, suspendedMember} {
		if got := offline["offline_cli_"+account]; len(got) != 1 || got[0] != "terminal" {
			t.Fatalf("%s granted terminal only has %v", account, got)
		}
	}
	// Each change that decides an offline right moves the host's peer_network topic (migration 196), so the host
	// refreshes its document; an update that leaves the deciding column as it was moves nothing (no flapping).
	topic := func() int64 {
		t.Helper()
		var g int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='peer_network'),0)
 + coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=$2 AND topic='peer_network'),0)`, host, owner).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	moves := func(what string, want bool, change func()) {
		t.Helper()
		before := topic()
		change()
		if moved := topic() != before; moved != want {
			t.Errorf("%s: host peer_network moved=%v, want %v", what, moved, want)
		}
	}
	// What a role allows ends with the role, and so does what an SSO exemption or optional SSO allowed (821): the host is
	// told at once and its next document lacks the scope.
	exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
 SELECT id,900,false,'role','admin','machine',$2,'files','[1,65536)' FROM paperboat.workspace_policies WHERE team_id=$1`, team, host)
	setMember := func(assignment string, value any) func() {
		return func() {
			exec(`UPDATE paperboat.team_members SET `+assignment+` WHERE team_id=$1 AND account_id=$2`, team, shellMember, value)
		}
	}
	setSSO := func(required bool, seconds int) func() {
		return func() {
			exec(`UPDATE paperboat.teams SET sso_required=$2,sso_session_seconds=$3,generation=generation+1 WHERE team_id=$1`, team, required, seconds)
		}
	}
	requireSSO := func(required bool) func() { return setSSO(required, 3600) }
	organization := "org_offline_" + suffix
	exec(`UPDATE paperboat.teams SET workos_organization_id=$2 WHERE team_id=$1`, team, organization)
	signIn := func() {
		exec(`SELECT paperboat.record_team_sso_signin($1,$2,$2||'@example.test')`, organization, shellMember)
	}
	granted := []string{"exec", "managed_ssh"}
	for _, step := range []struct {
		what   string
		change func()
		want   []string
	}{
		{"made an admin", setMember("role=$3", "admin"), []string{"exec", "file_transfer", "managed_ssh"}},
		{"admin demoted", setMember("role=$3", "member"), granted},
		{"exempted from SSO", setMember("sso_exempt=$3", true), granted},
		{"SSO required, exempted", requireSSO(true), granted},
		{"exemption removed", setMember("sso_exempt=$3", false), nil},
		{"SSO optional again", requireSSO(false), granted},
		{"SSO required", requireSSO(true), nil},
		{"signed in with SSO", signIn, granted},
		{"sign-in is an hour old", func() {
			setMember("sso_verified_at=$3", now.Add(-time.Hour))()
			setSSO(true, 7200)()
		}, granted},
		{"SSO session made shorter", setSSO(true, 1800), nil},
		{"signed in again", signIn, granted},
		{"SSO optional", requireSSO(false), granted},
	} {
		moves(step.what, true, step.change)
		scopes, _ := read(AuthorityUntilRevoked)
		if got := scopes["offline_cli_"+shellMember]; !slices.Equal(got, step.want) {
			t.Errorf("%s: the host's document allows %v, want %v", step.what, got, step.want)
		}
	}
	requireSSO(true)()
	moves("same SSO sign-in again, SSO required", false, signIn)
	// An SSO session ends by time, with no write: the machine's next document after it lacks the member, stored or not.
	exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '1 hour'+interval '3 seconds' WHERE team_id=$1 AND account_id=$2`, team, shellMember)
	requireSSO(true)()
	if before, _ := read(AuthorityUntilRevoked); !slices.Equal(before["offline_cli_"+shellMember], granted) {
		t.Errorf("before the SSO session ends: %v, want %v", before["offline_cli_"+shellMember], granted)
	}
	time.Sleep(3500 * time.Millisecond)
	if ended, _ := read(AuthorityUntilRevoked); len(ended["offline_cli_"+shellMember]) != 0 {
		t.Errorf("after the SSO session ended: %v, want none", ended["offline_cli_"+shellMember])
	}
	requireSSO(false)()
	moves("same role written again", false, setMember("role=$3", "member"))
	moves("new owner", true, func() { exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, team, suspendedMember) })
	exec(`UPDATE paperboat.teams SET owner_account=$2 WHERE team_id=$1`, team, owner)
	moves("same status written again", false, func() { exec(`UPDATE paperboat.users SET status=status WHERE id=$1`, member) })
	moves("same suspension written again", false, func() { exec(`UPDATE paperboat.teams SET suspended=suspended WHERE team_id=$1`, team) })
	// A disabled account has no offline rights (online, its sessions are refused).
	moves("member disabled", true, func() { exec(`UPDATE paperboat.users SET status='disabled' WHERE id=$1`, member) })
	// A revoked grant leaves the member's next document without the scope.
	moves("grant revoked", true, func() {
		teamstest.SetMachineAccess(t, store, team, host, revokedMember)
		teamstest.SetMachineAccess(t, store, team, host, shellMember)
	})
	after, _ := read(AuthorityUntilRevoked)
	// The relay pairs only reciprocal memberships, so the member's side losing the host ends the pair; the host's side
	// names resources, not members, and is shared with every member still granted.
	if got := relayMemberships(shellMember, "offline_cli_"+shellMember); len(got) != 0 {
		t.Errorf("relay grant of %s still holds the host after its grant was revoked: %v", shellMember, got)
	}
	for _, account := range []string{revokedMember, shellMember} {
		if got := cliHostScopes(account, AuthorityUntilRevoked); len(got) != 0 {
			t.Errorf("CLI document host scopes of %s after the grant was revoked: %v", account, got)
		}
	}
	if got := after["offline_cli_"+member]; len(got) != 0 {
		t.Errorf("a disabled member still has offline scopes %v", got)
	}
	if got := after["offline_cli_"+revokedMember]; len(got) != 0 {
		t.Errorf("member scopes after the grant was revoked: %v", got)
	}
	if got := after["offline_cli_"+suspendedMember]; len(got) != 1 {
		t.Fatalf("an unaffected member lost its scopes: %v", got)
	}
	// A grant or the team's private access setting also moves machine_access (migration 206): on a carrier
	// install the engine that admits native streams wakes on machine_access only (F9-04: a new grant waited for
	// the next renewal, a setting change published nothing).
	accessMoves := func(what string, want bool, change func()) {
		t.Helper()
		access := func() (g int64) {
			if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.machine_topic_generations WHERE machine_id=$1 AND topic='machine_access'),0)`, host).Scan(&g); err != nil {
				t.Fatal(err)
			}
			return g
		}
		before := access()
		change()
		if moved := access() != before; moved != want {
			t.Errorf("%s: host machine_access moved=%v, want %v", what, moved, want)
		}
	}
	accessMoves("private access setting changed", true, func() {
		exec(`UPDATE paperboat.teams SET allow_private_access=NOT allow_private_access WHERE team_id=$1`, team)
	})
	accessMoves("same private access setting written again", false, func() {
		exec(`UPDATE paperboat.teams SET allow_private_access=allow_private_access WHERE team_id=$1`, team)
	})
	accessMoves("grant added", true, func() { teamstest.SetMachineAccess(t, store, team, host, revokedMember, "terminal") })
	// The members' daemons learn of the change too (migration 207): their account inventory topic moves, or `pb access
	// machine` did not know the shared machine for minutes after the grant (F9-04).
	// machine_access too (migration 209): the daemon refreshes its machine list within a second on it.
	memberInventory := func() (g int64) {
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='inventory'),0)
 * 1000000 + coalesce((SELECT generation FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='machine_access'),0)`, suspendedMember).Scan(&g); err != nil {
			t.Fatal(err)
		}
		return g
	}
	for what, change := range map[string]func(){
		"grant added": func() { teamstest.SetMachineAccess(t, store, team, host, revokedMember, "terminal", "exec") },
		"private access setting changed": func() {
			exec(`UPDATE paperboat.teams SET allow_private_access=NOT allow_private_access WHERE team_id=$1`, team)
		},
	} {
		before := memberInventory()
		change()
		if memberInventory() == before {
			t.Errorf("%s: a team member's account inventory did not move", what)
		}
	}
	// A suspended team gives none (no trigger stands behind an offline right).
	moves("team suspended", true, func() {
		exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, owner)
	})
	if after, _ := read(AuthorityUntilRevoked); len(after["offline_cli_"+suspendedMember]) != 0 {
		t.Errorf("a suspended team's member still has offline scopes %v", after["offline_cli_"+suspendedMember])
	}

	// A machine shared out of the team (or back in) ends (or starts) every member's rights on it.
	moves("binding written again", false, func() {
		exec(`UPDATE paperboat.team_resource_bindings SET active=active WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2`, team, host)
	})
	moves("machine unshared from the team", true, func() {
		exec(`UPDATE paperboat.team_resource_bindings SET active=false WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2`, team, host)
	})
	moves("machine shared into the team again", true, func() {
		exec(`UPDATE paperboat.team_resource_bindings SET active=true WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2`, team, host)
	})
	moves("binding deleted", true, func() {
		exec(`DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1 AND resource_kind='machine' AND resource_id=$2`, team, host)
	})

	// An earlier daemon gets no offline scopes and expiring mesh scopes.
	legacy, legacyMesh := read("")
	if len(legacy) != 0 || slices.Contains(legacyMesh, 0) {
		t.Errorf("earlier daemon: offline %v, mesh expiries %v", legacy, legacyMesh)
	}
	if _, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "configuration_unknown_" + suffix, UserID: owner, EndpointID: host, Authority: "until_revoked_v9"}); err != ErrInvalid {
		t.Errorf("unknown authority: %v, want ErrInvalid", err)
	}
	// API-token endpoints require online, scoped operation descriptors; they never inherit
	// the creator's persistent offline machine rights.
	token := "offline_sdk_token_" + suffix
	ownerCLI := "offline_cli_" + owner
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `UPDATE paperboat.cli_client_sessions SET recipe_id=NULL WHERE id=$1`, ownerCLI)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.recipes WHERE id=$1`, token)
	})
	exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,'sdk','','{"expires":"90d","reach":[{"dst":["machine:*"],"allow":["exec"]}]}',decode(md5($1)||md5($1),'hex'),now()+interval '1 hour')`, token, owner)
	exec(`UPDATE paperboat.cli_client_sessions SET recipe_id=$2 WHERE id=$1`, ownerCLI, token)
	if tokenRights, _ := read(AuthorityUntilRevoked); len(tokenRights[ownerCLI]) != 0 {
		t.Fatal("token-backed endpoint inherited persistent offline rights")
	}
	// A host whose environment is revoked gets no document at all, so no offline rights.
	exec(`UPDATE paperboat.control_environments SET revoked_at=now() WHERE id=$1`, "env_"+host)
	if _, err := service.Configuration(ctx, NetworkConfigRequest{OperationID: "configuration_revoked_env_" + suffix, UserID: owner, EndpointID: host, Authority: AuthorityUntilRevoked}); !errors.Is(err, ErrDenied) {
		t.Errorf("a host with a revoked environment: %v, want ErrDenied", err)
	}
}
