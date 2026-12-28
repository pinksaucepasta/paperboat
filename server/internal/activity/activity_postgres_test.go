package activity

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func openTestStore(t *testing.T) *db.DB {
	t.Helper()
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
	t.Cleanup(func() { store.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	return store
}

// Retention is per workspace plan, and nothing but the prune job can delete an event.
func TestPostgresAuditRetentionPerPlan(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()
	suffix := fmt.Sprint(time.Now().UnixNano())
	free, pro, team := "ret_free_"+suffix, "ret_pro_"+suffix, "ret-team-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active'),($2,$2,$2||'@example.test','active')`, free, pro)
	exec(`INSERT INTO billing_workspaces(id,user_id,state,quantity,period_start,period_end) VALUES('personal:'||$1,$1,'active',1,now()-interval '1 day',now()+interval '29 days')`, pro)
	exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Retention team')`, team, free)
	event := func(id, kind, resource string, age string) {
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata,created_at) VALUES($1,$2,'user','test.event',$3,$4,'{}',now()-$5::interval)`, id+suffix, free, kind, resource, age)
	}
	event("free_old_", "user", free, "40 days")
	event("free_new_", "user", free, "10 days")
	event("pro_mid_", "user", pro, "40 days")
	event("pro_old_", "user", pro, "100 days")
	event("team_mid_", "team", team, "100 days")
	event("team_old_", "team", team, "400 days")
	if _, err := store.SQL().ExecContext(ctx, `DELETE FROM audit_events WHERE id=$1`, "free_old_"+suffix); err == nil {
		t.Fatal("an event was deleted outside the prune job")
	}
	s := New(store, config.Default().Business)
	for range 20 {
		n, err := s.Prune(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
	}
	want := map[string]bool{"free_old_": false, "free_new_": true, "pro_mid_": true, "pro_old_": false, "team_mid_": true, "team_old_": false}
	for prefix, kept := range want {
		var n int
		if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM audit_events WHERE id=$1`, prefix+suffix).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if (n == 1) != kept {
			t.Errorf("%s kept=%v, want %v", prefix, n == 1, kept)
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE audit_events SET metadata='{}' WHERE id=$1`, "free_new_"+suffix); err == nil {
		t.Fatal("an event was updated")
	}
}

// Automatic and connection events stay out of the default list (unless denied),
// appear under area=automatic, and are always present in exports.
func TestPostgresAutomaticEventsListAndExport(t *testing.T) {
	store := openTestStore(t)
	ctx := t.Context()
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, team := "auto_owner_"+suffix, "auto-team-"+suffix
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, owner)
	exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Automatic team')`, team, owner)
	exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'owner',true)`, team, owner)
	auto := audit.TypesIn(audit.Automatic)
	if len(auto) == 0 {
		t.Fatal("audit.TypesIn(audit.Automatic) is empty")
	}
	for i, eventType := range auto {
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata,result,created_at)
 VALUES($1,$2,'user',$3,'team',$4,'{}','success',now()-$5::interval)`, fmt.Sprintf("auto_%s_%d", suffix, i), owner, eventType, team, fmt.Sprintf("%d seconds", i+1))
	}
	deniedID := "auto_denied_" + suffix
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata,result,reason,created_at)
 VALUES($1,$2,'user',$3,'team',$4,'{}','denied','policy',now())`, deniedID, owner, auto[0], team)
	s := New(store, config.Default().Business)
	scope := workspace.Scope{ID: team, TeamID: team}
	def, err := s.List(ctx, owner, scope, Query{Limit: MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	defIDs := map[string]bool{}
	for _, ev := range def.Items {
		defIDs[ev.ID] = true
		if ev.Result == audit.ResultSuccess && slices.Contains(auto, ev.Action) {
			t.Fatalf("default list included automatic success event %s (%s)", ev.Action, ev.ID)
		}
	}
	if !defIDs[deniedID] {
		t.Fatalf("default list omitted denied automatic event %s (%s)", auto[0], deniedID)
	}
	onlyAuto, err := s.List(ctx, owner, scope, Query{Area: audit.Automatic, Limit: MaxLimit})
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, ev := range onlyAuto.Items {
		listed[ev.Action] = true
	}
	for _, eventType := range auto {
		if !listed[eventType] {
			t.Fatalf("area=automatic omitted %s", eventType)
		}
	}
	var buf bytes.Buffer
	if err := s.Export(ctx, owner, scope, Query{}, "jsonl", &buf); err != nil {
		t.Fatal(err)
	}
	exported := map[string]bool{}
	exportedIDs := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatal(err)
		}
		exported[ev.Action] = true
		exportedIDs[ev.ID] = true
	}
	for _, eventType := range auto {
		if !exported[eventType] {
			t.Fatalf("export omitted %s", eventType)
		}
	}
	if !exportedIDs[deniedID] {
		t.Fatalf("export omitted denied automatic event %s", deniedID)
	}
}
