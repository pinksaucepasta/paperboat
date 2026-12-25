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
	f := newBasisFixture(t, ctx, 1, 1, 1)
	own, cli := f.endpoints[0], f.endpoints[1]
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
	// An open session pairs a login that asks for no standing rights with the team's computer too.
	if _, _, teams := configure(cli, ""); teams != 1 {
		t.Fatalf("a login without standing rights depends on %d teams, want 1", teams)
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
