package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/testutil"
)

// The lists of temporary and of lasting tunnels take their candidates from the hosts an account may manage tunnels on
// (own personal machines, team machines whose workspace policy gives it tunnel_manage) and decide them with each host
// check computed once per host. For every actor, workspace, machine and state the lists must equal what the access
// functions alone allow, page for page, and their counts the lists' length.
func TestPublicationListCandidatesMatchTheAccessRulesOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	f := newPublicationFixture(t, ctx, store)
	s, team, users, machines := f.s, f.team, f.users, f.machines
	// Every state of a temporary tunnel; k%7 also puts pairs at the same instant, which the id orders.
	if _, err := store.SQL().ExecContext(ctx, `WITH n AS (SELECT id, row_number() OVER (ORDER BY id) AS k FROM paperboat.tunnels WHERE id LIKE 'pc_leased_%_'||$1),
 l AS (UPDATE paperboat.tunnel_leases l SET end_reason=CASE n.k%7 WHEN 1 THEN 'stopped' WHEN 2 THEN 'expired' WHEN 3 THEN 'owner_lost' WHEN 4 THEN 'failed' END,
  allocation_state=CASE WHEN n.k%7=5 THEN 'ready' ELSE 'pending' END, edge_state=CASE WHEN n.k%14=5 THEN 'ready' ELSE 'pending' END,
  origin_state=CASE WHEN n.k%14=5 THEN 'ready' ELSE 'unknown' END FROM n WHERE n.id=l.tunnel_id)
UPDATE paperboat.tunnels t SET created_at=now()-(n.k/2)*interval '1 second',
 desired_state=CASE WHEN n.k%7 BETWEEN 1 AND 4 THEN 'deleted' ELSE 'active' END, deleted_at=CASE WHEN n.k%7 BETWEEN 1 AND 4 THEN now() END FROM n WHERE n.id=t.id`, s); err != nil {
		t.Fatal(err)
	}
	type filter struct {
		actor, machine, state, owner string
		set                          bool
		team                         sql.NullString
	}
	// What a state means, over tunnels t and the lease l a temporary one has.
	states := map[string]map[string]string{
		"temporary": {"": "l.end_reason IS NULL", "all": "true", "ended": "l.end_reason IS NOT NULL", "stopped": "l.end_reason IN ('stopped','failed')", "expired": "l.end_reason='expired'",
			"owner_disconnected": "l.end_reason='owner_lost'", "allocating": "l.end_reason IS NULL AND l.allocation_state<>'ready'", "connecting": "l.end_reason IS NULL AND l.allocation_state='ready' AND (l.edge_state<>'ready' OR l.origin_state<>'ready')",
			"ready": "l.end_reason IS NULL AND l.allocation_state='ready' AND l.edge_state='ready' AND l.origin_state='ready'"},
		"lasting": {"": "t.deleted_at IS NULL", "live": "t.desired_state='active'", "deleted": "t.deleted_at IS NOT NULL"},
	}
	// An ended or deleted tunnel is decided as if it still ran: the functions answer no for a deleted one.
	reference := func(kind string, f filter) []string {
		t.Helper()
		rows, err := store.SQL().QueryContext(ctx, `SELECT t.id FROM paperboat.tunnels t LEFT JOIN paperboat.tunnel_leases l ON l.tunnel_id=t.id JOIN paperboat.user_machines m ON m.id=t.created_by_host_id AND m.deleted_at IS NULL
WHERE t.id LIKE 'pc_%_'||$4 AND (l.tunnel_id IS NOT NULL)=$6 AND (`+states[kind][f.state]+`) AND ($5='' OR t.created_by_host_id=$5)
 AND ($7='' OR ($7='mine')=(t.account_id=$1))
 AND paperboat.tunnel_management_decision($1,t.id,t.account_id,t.owner_team_id,t.access_mode,t.deleted_at IS NOT NULL,m.user_id,m.owner_team_id,m.configured_capabilities,
  t.owner_team_id IS NOT NULL AND paperboat.workspace_publisher_host_capability_allowed($1,t.owner_team_id,m.id,'tunnel_manage'),paperboat.machine_capability_allowed($1,m.id,'tunnel_manage'))
 AND (t.deleted_at IS NOT NULL OR paperboat.tunnel_management_allowed($1,t.id))
 AND (NOT $2 OR paperboat.workspace_tunnel_management_decision($1,$3,t.id,t.account_id,t.owner_team_id,t.access_mode,m.user_id,m.owner_team_id,m.configured_capabilities,
  $3::text IS NOT NULL AND paperboat.workspace_publisher_host_capability_allowed($1,$3,m.id,'tunnel_manage')))
 AND (NOT $2 OR t.deleted_at IS NOT NULL OR paperboat.workspace_tunnel_management_allowed($1,$3,t.id))
ORDER BY t.created_at DESC, t.id DESC`, f.actor, f.set, f.team, s, f.machine, kind == "temporary", f.owner)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var ids []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return ids
	}
	type row struct {
		id string
		at time.Time
	}
	page := func(kind string, f filter, limit int32, after row) (out []row) {
		t.Helper()
		at, id := sql.NullTime{Time: after.at, Valid: after.id != ""}, sql.NullString{String: after.id, Valid: after.id != ""}
		if kind == "temporary" {
			rows, err := store.Queries().ListPreviewLeasesV1(ctx, dbsqlc.ListPreviewLeasesV1Params{AccountID: f.actor, RowLimit: limit, WorkspaceSet: f.set, WorkspaceTeamID: f.team, Q: s, State: f.state, Owner: f.owner, MachineID: f.machine, AfterCreatedAt: at, AfterID: id})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				out = append(out, row{r.ID, r.CreatedAt})
			}
			return out
		}
		rows, err := store.Queries().ListPreviewTunnelsV1(ctx, dbsqlc.ListPreviewTunnelsV1Params{AccountID: f.actor, RowLimit: limit, WorkspaceSet: f.set, WorkspaceTeamID: f.team, Q: s, State: f.state, Owner: f.owner, MachineID: f.machine, AfterCreatedAt: at, AfterID: id})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			out = append(out, row{r.ID, r.CreatedAt})
		}
		return out
	}
	count := func(kind string, f filter) (total int64) {
		t.Helper()
		var err error
		if kind == "temporary" {
			total, err = store.Queries().CountPreviewLeasesV1(ctx, dbsqlc.CountPreviewLeasesV1Params{AccountID: f.actor, WorkspaceSet: f.set, WorkspaceTeamID: f.team, Q: s, State: f.state, Owner: f.owner, MachineID: f.machine})
		} else {
			total, err = store.Queries().CountPreviewTunnelsV1(ctx, dbsqlc.CountPreviewTunnelsV1Params{AccountID: f.actor, WorkspaceSet: f.set, WorkspaceTeamID: f.team, Q: s, State: f.state, Owner: f.owner, MachineID: f.machine})
		}
		if err != nil {
			t.Fatal(err)
		}
		return total
	}
	ids := func(rows []row) (out []string) {
		for _, r := range rows {
			out = append(out, r.id)
		}
		return out
	}
	seen := map[string]int{}
	sweep := func(stage string) {
		t.Helper()
		for _, actor := range users {
			for _, scope := range []filter{{}, {set: true}, {set: true, team: sql.NullString{String: team, Valid: true}}} {
				scope.actor = actor
				for kind, named := range states {
					filters := []filter{scope}
					for _, machine := range machines {
						on := scope
						on.machine = machine
						filters = append(filters, on)
					}
					for state := range named {
						in := scope
						in.state = state
						filters = append(filters, in)
					}
					for _, owner := range []string{"mine", "shared"} {
						by := scope
						by.owner = owner
						filters = append(filters, by)
					}
					for _, f := range filters {
						got, want := ids(page(kind, f, 200, row{})), reference(kind, f)
						if !slices.Equal(got, want) {
							t.Fatalf("%s: %s tunnels of %+v: listed %v, access rules allow %v", stage, kind, f, got, want)
						}
						if total := count(kind, f); total != int64(len(want)) {
							t.Fatalf("%s: %s tunnels of %+v: counted %d, listed %d", stage, kind, f, total, len(want))
						}
						seen[stage+" "+kind] += len(got)
						seen[kind+" "+f.state] += len(got)
						if f.machine != "" {
							seen["machine"] += len(got)
						}
					}
					// Walking the cursor in pages of 3 lists exactly the full list (the lists stop deciding at the page).
					var walked []row
					for next := page(kind, scope, 3, row{}); len(next) > 0; next = page(kind, scope, 3, walked[len(walked)-1]) {
						walked = append(walked, next...)
					}
					if want := reference(kind, scope); !slices.Equal(ids(walked), want) {
						t.Fatalf("%s: paging the %s tunnels of %+v: walked %v, full list %v", stage, kind, scope, ids(walked), want)
					}
				}
			}
		}
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	stages := []string{"initial", "suspended team", "unpaid team", "removed member", "machine switched off", "deleted machine"}
	sweep(stages[0])
	exec(`UPDATE paperboat.teams SET suspended=true,suspended_at=now(),suspended_by=$2 WHERE team_id=$1`, team, users[0])
	sweep(stages[1])
	exec(`UPDATE paperboat.teams SET suspended=false,suspended_at=NULL,suspended_by=NULL WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.billing_workspaces SET state='unpaid' WHERE team_id=$1`, team)
	sweep(stages[2])
	exec(`UPDATE paperboat.billing_workspaces SET state='active' WHERE team_id=$1`, team)
	exec(`UPDATE paperboat.team_members SET active=false WHERE team_id=$1 AND account_id=$2`, team, users[2])
	sweep(stages[3])
	exec(`UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['terminal_host'] WHERE id=$1`, "pc_machine_team_picked_"+s)
	sweep(stages[4])
	exec(`UPDATE paperboat.user_machines SET configured_capabilities=ARRAY['terminal_host'] WHERE id=$1`, "pc_machine_outsider_own_"+s)
	switched := filter{actor: users[4], machine: "pc_machine_outsider_own_" + s}
	if temporary, lasting := len(page("temporary", switched, 200, row{})), len(page("lasting", switched, 200, row{})); temporary == 0 || lasting != 0 {
		t.Fatalf("hosting off on their own machine: the owner sees %d temporary and %d lasting tunnels, want some and none", temporary, lasting)
	}
	sweep("hosting off")
	exec(`UPDATE paperboat.user_machines SET deleted_at=now(),state='deleted' WHERE id=$1`, "pc_machine_member_own_"+s)
	sweep(stages[5])
	parts := []string{"machine"}
	for kind, named := range states {
		for _, stage := range stages {
			parts = append(parts, stage+" "+kind)
		}
		for state := range named {
			parts = append(parts, kind+" "+state)
		}
	}
	for _, part := range parts {
		if seen[part] == 0 {
			t.Errorf("fixture too weak: nothing listed for %q", part)
		}
	}
}

// publicationFixture is a team with every shape of publication access: owner, admin, members and an outsider;
// team machines with per-account, role, group-on-tag, every-machine and deny rules; personal machines, a machine
// shared into the team, a revoked host; temporary and lasting tunnels on each host in every access mode, owned personally,
// by the team or shared by binding, and a deleted tunnel.
type publicationFixture struct {
	s, team         string
	users, machines []string
}

func newPublicationFixture(t *testing.T, ctx context.Context, store *DB) publicationFixture {
	t.Helper()
	s := fmt.Sprint(time.Now().UnixNano())
	owner, admin, member, picked, outsider := "pc_owner_"+s, "pc_admin_"+s, "pc_member_"+s, "pc_picked_"+s, "pc_outsider_"+s
	users := []string{owner, admin, member, picked, outsider}
	team := "pc-team-" + s
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) SELECT x,x,x||'@example.test','active' FROM unnest($1::text[]) x`, users)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation) VALUES($1,$2,1)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end)
VALUES($1,$2,'active','team',5,now()-interval '1 hour',now()+interval '1 hour')`, "bw_"+team, team)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES
($1,$2,1,'member',true),($1,$3,1,'admin',true),($1,$4,1,'member',true),($1,$5,1,'member',true)`, team, owner, admin, member, picked)
	machine := func(name, user string, ownerTeam any) string {
		id := "pc_machine_" + name + "_" + s
		exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,owner_team_id,
configured_capabilities,observed_capabilities) VALUES($1,$2,$1,$3,'linux','amd64','/w','online','occupied',true,$4,ARRAY['tunnel_host','terminal_host'],ARRAY['tunnel_host'])`,
			id, user, "pc-"+strings.ReplaceAll(name, "_", "-"), ownerTeam)
		if ownerTeam != nil {
			exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, team, id, user)
		}
		return id
	}
	// Machine access is the team's workspace policy (migration 128): a rule per machine for every member or one.
	exec(`INSERT INTO paperboat.workspace_policies(team_id,version,source,digest) VALUES($1,1,'{}','sha256:test')`, team)
	grant := func(machine string, account any, capabilities ...string) {
		kind, subject := "role", any("member")
		if account != nil {
			kind, subject = "account", account
		}
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT p.id,0,false,$2,$3,'machine',$4,c,int4range(1,65536) FROM paperboat.workspace_policies p,unnest($5::text[]) c WHERE p.team_id=$1`,
			team, kind, subject, machine, capabilities)
	}
	teamAll, teamPicked, teamNone := machine("team_all", admin, team), machine("team_picked", owner, team), machine("team_none", member, team)
	memberOwn, outsiderOwn := machine("member_own", member, nil), machine("outsider_own", outsider, nil)
	shared := machine("shared", outsider, nil)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES($1,'machine',$2,$3,true,1)`, team, shared, outsider)
	grant(teamAll, nil, "tunnel_manage", "terminal")
	grant(teamPicked, picked, "tunnel_manage")
	grant(teamNone, nil, "terminal")
	grant(shared, nil, "tunnel_manage")
	// The other rule shapes: a group on a tag, a role on every machine, and a deny that wins over an allow.
	rule := func(deny bool, subjectKind, subject, targetKind, target, action string) {
		exec(`INSERT INTO paperboat.workspace_policy_rules(policy_id,rule,deny,subject_kind,subject_id,target_kind,target_id,action,ports)
SELECT id,1,$2,$3,$4,$5,$6,$7,int4range(1,65536) FROM paperboat.workspace_policies WHERE team_id=$1`, team, deny, subjectKind, subject, targetKind, target, action)
	}
	exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) SELECT id,'build',$2 FROM paperboat.workspace_policies WHERE team_id=$1`, team, teamNone)
	exec(`INSERT INTO paperboat.workspace_policy_groups(policy_id,group_name,account_id) SELECT id,'ops',$2 FROM paperboat.workspace_policies WHERE team_id=$1`, team, picked)
	rule(false, "group", "ops", "tag", "build", "tunnel_manage")
	rule(false, "role", "admin", "all_machines", "", "tunnel_manage")
	rule(true, "account", member, "machine", teamAll, "tunnel_manage")

	leased := func(id, host, account, machine, mode string, ownerTeam any) {
		owned, _ := ownerTeam.(string)
		testutil.LeasedTunnel{ID: id, Host: host, Account: account, Team: owned, Machine: machine, SessionKind: "local_lease", AccessMode: mode}.Insert(t, store.SQL())
	}
	type publication struct {
		host, account, mode string
		team                any
	}
	var publications []publication
	for _, host := range []struct {
		id, account string
		team        any
	}{{teamAll, admin, team}, {teamPicked, owner, team}, {teamNone, member, team}, {memberOwn, member, nil}, {outsiderOwn, outsider, nil}, {shared, outsider, nil}, {shared, outsider, team}} {
		for _, mode := range []string{"public", "private", "team"} {
			publications = append(publications, publication{host.id, host.account, mode, host.team})
		}
	}
	for i, p := range publications {
		leased(fmt.Sprintf("pc_leased_%d_%s", i, s), fmt.Sprintf("pc%d-%s.example.test", i, s), p.account, p.host, p.mode, p.team)
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$2,$8)`, fmt.Sprintf("pc_tunnel_%d_%s", i, s), p.account, fmt.Sprintf("pc-%d", i), p.mode, "endpoint_"+uuid.NewString(),
			fmt.Sprintf("https://pct%d-%s.example.test", i, s), p.host, p.team)
	}
	// A personal temporary and a personal lasting tunnel shared to the team by binding.
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active,generation) VALUES
($1,'tunnel',$2,$3,true,1),($1,'tunnel',$4,$3,true,1)`, team, fmt.Sprintf("pc_leased_%d_%s", 17, s), outsider, fmt.Sprintf("pc_tunnel_%d_%s", 17, s))

	revoked := machine("revoked", admin, team)
	grant(revoked, nil, "tunnel_manage")
	for i, mode := range []string{"public", "private", "team"} {
		leased(fmt.Sprintf("pc_leased_r%d_%s", i, s), fmt.Sprintf("pcr%d-%s.example.test", i, s), admin, revoked, mode, team)
		exec(`INSERT INTO paperboat.tunnels(id,account_id,name,access_mode,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,owner_team_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$2,$8)`, fmt.Sprintf("pc_tunnel_r%d_%s", i, s), admin, fmt.Sprintf("pc-r%d", i), mode, "endpoint_"+uuid.NewString(),
			fmt.Sprintf("https://pctr%d-%s.example.test", i, s), revoked, team)
	}
	exec(`UPDATE paperboat.user_machines SET revoked_at=now() WHERE id=$1`, revoked)
	exec(`UPDATE paperboat.tunnels SET deleted_at=now(),desired_state='deleted' WHERE id=$1`, fmt.Sprintf("pc_tunnel_%d_%s", 8, s))
	var machines []string
	rows, err := store.SQL().QueryContext(ctx, `SELECT id FROM paperboat.user_machines WHERE id LIKE 'pc_machine_%_'||$1 ORDER BY id`, s)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		machines = append(machines, id)
	}
	rows.Close()
	return publicationFixture{s: s, team: team, users: users, machines: machines}
}

func TestRemovedMachinePublicationsAreNotVisibleOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	f := newPublicationFixture(t, ctx, store)
	actor := f.users[2]
	machine := "pc_machine_member_own_" + f.s
	check := func(want bool) {
		t.Helper()
		for _, id := range []string{"pc_leased_9_" + f.s, "pc_tunnel_9_" + f.s} {
			var allowed, inWorkspace bool
			if err := store.SQL().QueryRowContext(ctx, `SELECT paperboat.tunnel_management_allowed($1,$2), paperboat.workspace_tunnel_management_allowed($1,NULL,$2)`, actor, id).Scan(&allowed, &inWorkspace); err != nil {
				t.Fatal(err)
			}
			if allowed != want || inWorkspace != want {
				t.Fatalf("management of %s = %v %v, want %v", id, allowed, inWorkspace, want)
			}
		}
		temporary, err := store.Queries().CountPreviewLeasesV1(ctx, dbsqlc.CountPreviewLeasesV1Params{AccountID: actor, Q: f.s, MachineID: machine})
		if err != nil {
			t.Fatal(err)
		}
		lasting, err := store.Queries().CountPreviewTunnelsV1(ctx, dbsqlc.CountPreviewTunnelsV1Params{AccountID: actor, Q: f.s, MachineID: machine})
		if err != nil {
			t.Fatal(err)
		}
		if (temporary > 0) != want || (lasting > 0) != want {
			t.Fatalf("%d temporary and %d lasting tunnels listed, want visible %v", temporary, lasting, want)
		}
	}
	check(true)
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET deleted_at=now(),state='deleted' WHERE id=$1`, machine); err != nil {
		t.Fatal(err)
	}
	check(false)
}
