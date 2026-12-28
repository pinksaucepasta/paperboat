package tunnelv1

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// ViewFacts.NavigationGated is the edge's plan test (workspace_navigation_gated) for the API: a public HTTP tunnel on
// Free is gated; the same on Pro, a private one, and a public TCP one are not.
func TestViewFactsNavigationGatePostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("PAPERBOAT_TEST_DATABASE_DSN"))
	if dsn == "" {
		t.Skip("set PAPERBOAT_TEST_DATABASE_DSN")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if os.Getenv("PAPERBOAT_TEST_SCHEMA_READY") != "1" {
		if err = db.Migrate(ctx, store); err != nil {
			t.Fatal(err)
		}
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	now := time.Now().UTC().Truncate(time.Microsecond)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := store.SQL().ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	var owners, tunnels []string
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, id := range tunnels {
			_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.tunnels WHERE id=$1`, id)
		}
		for _, owner := range owners {
			_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.user_machines WHERE user_id=$1`, owner)
			_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.billing_workspaces WHERE id='personal:'||$1`, owner)
			_, _ = store.SQL().ExecContext(c, `DELETE FROM paperboat.users WHERE id=$1`, owner)
		}
	})
	mk := func(name string, pro bool, mode, protocol string) string {
		t.Helper()
		owner, machine, tunnel, route := "usr_ea_"+name+"_"+suffix, "host_ea_"+name+"_"+suffix, "tun_ea_"+name+"_"+suffix, "rte_ea_"+name+"_"+suffix
		endpointID := fmt.Sprintf("00000000-0000-4000-8%03d-%s", len(tunnels), suffix[len(suffix)-12:])
		host := endpointID + ".tunnels.example.test"
		owners, tunnels = append(owners, owner), append(tunnels, tunnel)
		exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,email_verified,status) VALUES($1,$1,$1||'@test.invalid',true,'active')`, owner)
		if pro {
			exec(`INSERT INTO paperboat.billing_workspaces(id,user_id,product_code,state,provider_subscription_id,period_start,period_end) VALUES('personal:'||$1,$1,'pro-monthly','active','sub_'||$1,now()-interval '1 day',now()+interval '1 day')`, owner)
		}
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state) VALUES($1,$2,$3,'ea-host','linux','amd64','/workspace','offline','released')`, machine, owner, "env_"+machine)
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,desired_state,access_mode,generation,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,created_at,updated_at) VALUES($1,$2,'eff-access','active',$6,1,$3,$4,$5,$2,$7,$7)`, tunnel, owner, "endpoint_"+endpointID, "https://"+host, machine, mode, now)
		if protocol == "http" {
			exec(`INSERT INTO paperboat.tunnel_routes(id,tunnel_id,name,protocol,match_type,match_hostname,path_prefix,priority,origin_scheme,origin_address,desired_state,generation,created_by_actor_id,updated_by_actor_id,created_at,updated_at) VALUES($1,$2,'a','http','managed',$3,'/',100,'http','127.0.0.1:3100','active',1,$4,$4,$5,$5)`, route, tunnel, host, owner, now)
		}
		return tunnel
	}
	free := mk("free", false, "public", "http")
	pro := mk("pro", true, "public", "http")
	private := mk("priv", false, "private", "http")
	noHTTP := mk("nohttp", false, "public", "")
	team := "team-ea-" + suffix
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owners[0])
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'tunnel',$2,$3,true)`, team, free, owners[0])
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_bindings WHERE team_id=$1`, team)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id=$1`, team)
	})
	repository, err := NewRepository(store, "targets.example.test")
	if err != nil {
		t.Fatal(err)
	}
	// Each tunnel here has its own owner (owners[i] owns tunnels[i]). Every owner asks for all four ids: only its own
	// tunnel can be answered, and only the Free owner's public HTTP one is gated.
	for i, owner := range owners {
		facts, err := repository.ViewFacts(ctx, []string{owner}, []string{free, pro, private, noHTTP})
		if err != nil {
			t.Fatal(err)
		}
		want := tunnels[i] == free
		if attached := facts.AttachedTeams[free]; want != (len(attached) == 1 && attached[0] == team) {
			t.Fatalf("owner of %s: attached teams = %v, want %s only for %s", tunnels[i], facts.AttachedTeams, team, free)
		}
		if facts.NavigationGated[tunnels[i]] != want || len(facts.NavigationGated) != map[bool]int{true: 1}[want] || len(facts.AddressChanges) != 0 {
			t.Fatalf("owner of %s: gated = %v changes = %v, want gated only %s", tunnels[i], facts.NavigationGated, facts.AddressChanges, free)
		}
	}
}
