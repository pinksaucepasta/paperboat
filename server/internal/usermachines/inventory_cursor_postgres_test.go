package usermachines

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams/teamstest"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The console pages machines by keyset cursor instead of loading every machine (PQ-04 C1): walking the
// cursor lists exactly the full list, every page carries the same total, and platform, tag, state=revoked and
// an address in q select what they name.
func TestMachineListCursorAndFiltersOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	user := fmt.Sprintf("cursor_user_%d", time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	// Seven machines in use whose alias order differs from their id order, one revoked, one disconnected (both removed).
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
SELECT $1||'_m'||g,$1,$1||'_e'||g,(ARRAY['bravo','alpha','delta','charlie','echo','foxtrot','golf','hotel','india'])[g],
 CASE WHEN g%3=0 THEN 'darwin' ELSE 'linux' END,'amd64','/w',
 CASE WHEN g=8 THEN 'revoked' WHEN g=9 THEN 'disconnected' WHEN g%2=0 THEN 'online' ELSE 'offline' END,
 CASE WHEN g>=8 THEN 'released' ELSE 'occupied' END,g%2=0 FROM generate_series(1,9) g`, user)
	exec(`UPDATE paperboat.user_machines SET revoked_at=now() WHERE id IN ($1,$2)`, user+"_m8", user+"_m9")
	exec(`INSERT INTO paperboat.workspace_policies(owner_account,version,source,digest) VALUES($1,1,'{}','sha256:test')`, user)
	exec(`INSERT INTO paperboat.workspace_policy_tags(policy_id,tag,machine_id) SELECT id,'tag:prod',$1||'_m'||g FROM paperboat.workspace_policies,generate_series(2,3) g WHERE owner_account=$1`, user)
	exec(`SELECT paperboat.ensure_machine_address_leases((SELECT user_id FROM paperboat.user_machines WHERE id=$1), ARRAY[$1]::text[])`, user+"_m5")
	var address string
	if err := store.SQL().QueryRowContext(ctx, `SELECT '127.100.'||(address_slot/256)||'.'||(address_slot%256) FROM paperboat.control_sync_leases WHERE machine_id=$1`, user+"_m5").Scan(&address); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO paperboat.user_machine_update_observations(user_machine_id,environment_id,schema,current_version,target_version,channel,state,error_code,operation_id,installation_generation,worker_generation,os_boot_id,rollback_count,observed_at,payload_hash)
 SELECT id,environment_id,$2,'2026.10.25.1','2026.10.25.1','stable','healthy',NULL,$1||'_op',1,1,'boot',0,now(),decode(repeat('00',32),'hex') FROM paperboat.user_machines WHERE id=$1||'_m1'`, user, UpdateObservationSchemaV1)
	service := New(store, nil, Policy{}, nil)
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	ids := func(items []UserMachine) []string {
		out := make([]string, len(items))
		for i, item := range items {
			out[i] = strings.TrimPrefix(item.ID, user+"_")
		}
		return out
	}
	full, total, more, err := service.ListInventory(personal, user, InventoryOptions{Limit: 200})
	if err != nil || total != 7 || more {
		t.Fatalf("full list: %d items, total %d, more %v, %v", len(full), total, more, err)
	}
	if got := ids(full); !slices.Equal(got, []string{"m2", "m4", "m6", "m1", "m3", "m5", "m7"}) {
		t.Fatalf("full list order %v, want the online ones by alias, then the offline ones by alias", got)
	}
	// Each item carries its update observation (the Machines page's version column), null before a report.
	for _, item := range full {
		reported := item.ID == user+"_m1"
		if (item.Update != nil) != reported || (reported && item.Update.CurrentVersion != "2026.10.25.1") {
			t.Fatalf("machine %s update observation %+v", item.ID, item.Update)
		}
	}
	// The machine page reads the same observation from GET /v1/machines/{id}.
	if one, err := service.Get(personal, user, user+"_m1"); err != nil || one.Update == nil || one.Update.CurrentVersion != "2026.10.25.1" {
		t.Fatalf("single machine update observation %+v, %v", one.Update, err)
	}
	var walked []string
	opts := InventoryOptions{Limit: 2}
	for page := 0; ; page++ {
		items, pageTotal, more, err := service.ListInventory(personal, user, opts)
		if err != nil || pageTotal != 7 {
			t.Fatalf("page %d: total %d, %v; want 7 on every page", page, pageTotal, err)
		}
		walked = append(walked, ids(items)...)
		if !more {
			break
		}
		last := items[len(items)-1].Position()
		opts.After = &last
	}
	if !slices.Equal(walked, ids(full)) {
		t.Fatalf("walking the cursor listed %v, the full list is %v", walked, ids(full))
	}
	for _, c := range []struct {
		name string
		opts InventoryOptions
		want []string
	}{
		{"platform", InventoryOptions{Limit: 50, Platform: "darwin"}, []string{"m6", "m3"}},
		{"tag", InventoryOptions{Limit: 50, Tag: "prod"}, []string{"m2", "m3"}},
		{"revoked and disconnected are gone", InventoryOptions{Limit: 50, State: "revoked"}, nil},
		{"address", InventoryOptions{Limit: 50, Q: address}, []string{"m5"}},
		{"hostname", InventoryOptions{Limit: 50, Q: "Echo.example.test"}, []string{"m5"}},
	} {
		items, total, _, err := service.ListInventory(personal, user, c.opts)
		if got := ids(items); err != nil || !slices.Equal(got, c.want) || total != len(c.want) {
			t.Errorf("%s: %v (total %d), %v; want %v", c.name, got, total, err, c.want)
		}
	}
	// The From recipes tab: one machine was paired from a recipe. source=recipe lists it (with the recipe's name),
	// direct lists the rest, empty lists all.
	exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,'ci-fleet','','{}'::jsonb,sha256(convert_to($1::text,'UTF8')),now()+interval '1 day')`, user+"_recipe", user)
	exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, user+"_m3", user+"_recipe")
	for _, c := range []struct {
		source string
		want   []string
	}{
		{"recipe", []string{"m3"}},
		{"direct", []string{"m2", "m4", "m6", "m1", "m5", "m7"}},
		{"", []string{"m2", "m4", "m6", "m1", "m3", "m5", "m7"}},
	} {
		items, total, _, err := service.ListInventory(personal, user, InventoryOptions{Limit: 50, Source: c.source})
		if got := ids(items); err != nil || !slices.Equal(got, c.want) || total != len(c.want) {
			t.Errorf("source %q: %v (total %d), %v; want %v", c.source, got, total, err, c.want)
		}
		for _, item := range items {
			if want := map[bool]string{true: "ci-fleet"}[item.ID == user+"_m3"]; item.Recipe != want {
				t.Errorf("source %q: %s recipe %q, want %q", c.source, item.ID, item.Recipe, want)
			}
		}
	}

	// Only the recipe's own workspace sees its name and matches source=recipe.
	teamA, teamB := "invrcp-a-"+strings.TrimPrefix(user, "cursor_user_"), "invrcp-b-"+strings.TrimPrefix(user, "cursor_user_")
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,display_name,generation) VALUES($1,$3,'A',1),($2,$3,'B',1)`, teamA, teamB, user)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$3,1,'admin',true),($2,$3,1,'admin',true)`, teamA, teamB, user)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,product_code,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour'),('team:'||$2,$2,'active','team-pro',2,now()-interval '1 hour',now()+interval '1 hour')`, teamA, teamB)
	exec(`INSERT INTO paperboat.team_resource_bindings(team_id,resource_kind,resource_id,owner_account,active) VALUES($1,'machine',$3,$4,true),($2,'machine',$3,$4,true),($1,'machine',$5,$4,true),($2,'machine',$5,$4,true)`, teamA, teamB, user+"_m3", user, user+"_m2")
	for _, tm := range []string{teamA, teamB} {
		for _, m := range []string{user + "_m2", user + "_m3"} {
			teamstest.SetMachineAccess(t, store, tm, m, "", "terminal")
		}
	}
	exec(`INSERT INTO paperboat.recipes(id,token_id,account_id,team_id,name,source,canonical,auth_hash,expires_at) VALUES($1,substr(md5($1),1,10),$2,$3,'team-a-fleet','','{}'::jsonb,sha256(convert_to($1::text,'UTF8')),now()+interval '1 day')`, user+"_team_recipe", user, teamA)
	exec(`INSERT INTO paperboat.recipe_machines(machine_id,recipe_id) VALUES($1,$2)`, user+"_m2", user+"_team_recipe")
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.workspace_policies WHERE team_id IN ($1,$2)`, teamA, teamB)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_resource_bindings WHERE team_id IN ($1,$2)`, teamA, teamB)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.billing_workspaces WHERE team_id IN ($1,$2)`, teamA, teamB)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.recipes WHERE id=$1`, user+"_team_recipe")
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.team_members WHERE team_id IN ($1,$2)`, teamA, teamB)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM paperboat.teams WHERE team_id IN ($1,$2)`, teamA, teamB)
	})
	teamACtx := workspace.WithContext(ctx, workspace.Scope{ID: teamA, TeamID: teamA})
	teamBCtx := workspace.WithContext(ctx, workspace.Scope{ID: teamB, TeamID: teamB})
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		machine string
		want    string
	}{
		{"personal sees personal recipe", personal, user + "_m3", "ci-fleet"},
		{"personal hides teamA recipe", personal, user + "_m2", ""},
		{"teamA sees teamA recipe", teamACtx, user + "_m2", "team-a-fleet"},
		{"teamA hides personal recipe", teamACtx, user + "_m3", ""},
		{"teamB hides personal recipe", teamBCtx, user + "_m3", ""},
		{"teamB hides teamA recipe", teamBCtx, user + "_m2", ""},
	} {
		items, _, _, err := service.ListInventory(tc.ctx, user, InventoryOptions{Limit: 50})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		found := false
		for _, item := range items {
			if item.ID == tc.machine {
				found = true
				if item.Recipe != tc.want {
					t.Errorf("%s: recipe=%q, want %q", tc.name, item.Recipe, tc.want)
				}
			}
		}
		if !found {
			t.Errorf("%s: machine %s not listed", tc.name, tc.machine)
		}
	}
	if items, total, _, err := service.ListInventory(teamBCtx, user, InventoryOptions{Limit: 50, Source: "recipe"}); err != nil || total != 0 || len(items) != 0 {
		t.Errorf("teamB source=recipe: %d (total %d), %v; want 0", len(items), total, err)
	}
	if items, total, _, err := service.ListInventory(teamACtx, user, InventoryOptions{Limit: 50, Source: "recipe"}); err != nil || total != 1 || ids(items)[0] != "m2" {
		t.Errorf("teamA source=recipe: %v (total %d), %v; want [m2]", ids(items), total, err)
	}
}

// A machine removed between the page's id read and its row load (15:36:05Z on 2026-11-12: a disconnect committed
// 30 ms before two machine lists) failed the whole list with 500 "machine inventory changed". Both reads are one
// snapshot now: the list answers as of its start.
func TestMachineListSurvivesRemovalDuringListOnPostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	user := fmt.Sprintf("removal_user_%d", time.Now().UnixNano())
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%v\n%s", err, query)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	exec(`INSERT INTO paperboat.user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online)
SELECT $1||'_m'||g,$1,$1||'_e'||g,'m'||g,'linux','amd64','/w','online','occupied',true FROM generate_series(1,2) g`, user)
	// The hook runs on the inventory flight's goroutine, where t.Fatal would hang the list: it records its error.
	var removeErr error
	inventoryIDsRead = func() {
		done := make(chan struct{})
		go func() { // another request: the list's own goroutine holds a connection
			defer close(done)
			_, removeErr = store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, user+"_m2")
		}()
		<-done
	}
	t.Cleanup(func() { inventoryIDsRead = nil })
	service := New(store, nil, Policy{}, nil)
	personal := workspace.WithContext(ctx, workspace.Scope{ID: "personal"})
	items, total, _, err := service.ListInventory(personal, user, InventoryOptions{Limit: 200})
	if removeErr != nil {
		t.Fatal(removeErr)
	}
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("list during removal: %d items, total %d, %v; want both machines as of the list's start", len(items), total, err)
	}
	inventoryIDsRead = nil
	// Unscoped, so the flight cannot hand back the first list (it shares identical lists for inventoryShareWindow).
	if items, total, _, err = service.ListInventory(ctx, user, InventoryOptions{Limit: 200}); err != nil || total != 1 || len(items) != 1 {
		t.Fatalf("list after removal: %d items, total %d, %v; want one machine", len(items), total, err)
	}
}
