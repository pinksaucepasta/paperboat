package peersessions

import (
	"context"
	"testing"
	"time"
)

// A login's relay grants name the teams they depend on. Once one is lost, the login's next configuration is the first
// grant the relays accept, once; the person's computers keep theirs, and a team that stands ends nothing.
func TestARelayGrantEndsWithItsTeamPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	f := newBasisFixture(t, ctx, 1, 2, 1)
	own, cli, scoped := f.endpoints[0], f.endpoints[1], f.endpoints[2]
	base := map[string]uint64{}
	configure := func(endpoint, authority string) (floor, config int64, teams int) {
		t.Helper()
		request := f.request(endpoint)
		request.Authority, request.BaseGeneration = authority, base[endpoint] // as an idle renewal
		if _, err := f.service.Configuration(ctx, request); err != nil {
			t.Fatal(err)
		}
		if err := f.store.SQL().QueryRowContext(ctx, `SELECT relay_revocation_generation,config_generation,cardinality(relay_teams) FROM paperboat.peer_network_identities WHERE endpoint_id=$1`, endpoint).Scan(&floor, &config, &teams); err != nil {
			t.Fatal(err)
		}
		base[endpoint] = uint64(config)
		return floor, config, teams
	}
	_, ownHeld, ownTeams := configure(own, AuthorityUntilRevoked)
	if ownTeams != 0 {
		t.Fatalf("the person's own computer depends on %d teams", ownTeams)
	}
	// A login that asks for no standing rights, or an API token of a narrower scope, depends on the team only while an open
	// session pairs it with the team's computer.
	f.exec(`INSERT INTO paperboat.api_tokens(id,account_id,name,secret_hash,expires_at,scope) VALUES($1,$2,'ci',sha256(convert_to($1,'UTF8')),now()+interval '1 day','[{"dst":["machine:*"],"allow":["exec"]}]')`, "tok_"+f.account, f.account)
	f.exec(`UPDATE paperboat.cli_client_sessions SET api_token_id=$2 WHERE id=$1`, scoped, "tok_"+f.account)
	for login, authority := range map[string]string{cli: "", scoped: AuthorityUntilRevoked} {
		if _, _, teams := configure(login, authority); teams != 0 {
			t.Fatalf("authority %q: a login that reaches no team computer depends on %d teams", authority, teams)
		}
		f.exec(`INSERT INTO paperboat.user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,team_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,helper_file_session_id,capabilities,operation_id,expires_at)
 VALUES('control_plane_signed','ras_'||$4,$1,$2,$3,$5||'_env_0',$4,'https://m.example.test','t_'||$4,'f_'||$4,ARRAY['exec'],'op_'||$4,now()+interval '5 minutes')`, f.hosts[0], f.account, f.team, login, f.owner)
		if _, _, teams := configure(login, authority); teams != 1 {
			t.Errorf("authority %q: a login with an open session on the team's computer depends on %d teams, want 1", authority, teams)
		}
		f.exec(`UPDATE paperboat.user_machine_access_sessions SET state='revoked',revoked_at=now(),revocation_reason='operation_ended' WHERE id='ras_'||$1`, login)
	}
	ssoIn := func(left string) {
		f.exec(`UPDATE paperboat.teams SET sso_required=true,sso_session_seconds=3600 WHERE team_id=$1`, f.team)
		f.exec(`UPDATE paperboat.team_members SET sso_verified_at=now()-interval '1 hour'+$3::interval WHERE team_id=$1 AND account_id=$2`, f.team, f.account, left)
	}
	for _, step := range []struct {
		name       string
		lose, back func()
	}{
		{"suspended", func() {
			f.exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=owner_account WHERE team_id=$1`, f.team)
		}, func() {
			f.exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, f.team)
		}},
		{"sign-in ran out", func() { ssoIn("2 seconds"); configure(cli, AuthorityUntilRevoked); time.Sleep(2500 * time.Millisecond) }, func() { ssoIn("1 hour") }},
		{"session shortened", func() {
			ssoIn("30 minutes")
			f.exec(`UPDATE paperboat.teams SET sso_session_seconds=60 WHERE team_id=$1`, f.team)
		}, func() { ssoIn("1 hour") }},
		{"plan ran out", func() {
			f.exec(`UPDATE paperboat.billing_workspaces SET period_end=now()+interval '2 seconds' WHERE team_id=$1`, f.team)
			configure(cli, AuthorityUntilRevoked)
			time.Sleep(2500 * time.Millisecond)
		}, func() {
			f.exec(`UPDATE paperboat.billing_workspaces SET period_end=now()+interval '1 hour' WHERE team_id=$1`, f.team)
		}},
		{"deleted", func() { f.exec(`UPDATE paperboat.teams SET deleted_at=now() WHERE team_id=$1`, f.team) }, nil},
	} {
		before, held, teams := configure(cli, AuthorityUntilRevoked)
		if teams != 1 || before > held {
			t.Fatalf("%s: before, the grant of generation %d depends on %d teams, relay floor %d", step.name, held, teams, before)
		}
		// An answer without the team ends no grant made with it, so it does not take the name away.
		if _, held, teams = configure(cli, ""); teams != 1 {
			t.Fatalf("%s: an answer without team machines took the team's name off the login", step.name)
		}
		step.lose()
		floor, config, teams := configure(cli, AuthorityUntilRevoked)
		if floor <= held || floor > config || teams != 0 {
			t.Errorf("%s: relay floor %d, configuration %d, %d teams; the grant with the team was %d", step.name, floor, config, teams, held)
		}
		if again, _, _ := configure(cli, AuthorityUntilRevoked); again != floor {
			t.Errorf("%s: the same loss moved the relay floor again, from %d to %d", step.name, floor, again)
		}
		if step.back != nil {
			step.back()
			f.exec(`SELECT paperboat.publish_peer_policy(ARRAY['account:'||$1])`, f.account)
			if err := f.service.policySync(ctx); err != nil {
				t.Fatal(err)
			}
			if after, _, teams := configure(cli, AuthorityUntilRevoked); after != floor || teams != 1 {
				t.Errorf("%s: with the team back the relay floor is %d (was %d) and the login has %d teams", step.name, after, floor, teams)
			}
		}
	}
	if floor, _, _ := configure(own, AuthorityUntilRevoked); floor > ownHeld {
		t.Errorf("the person's own computer lost its relay grant %d to floor %d", ownHeld, floor)
	}
}
