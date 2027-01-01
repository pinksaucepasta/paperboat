package productusage

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
)

const keep = 200 * 24 * time.Hour

// testStore is an empty log and no counters: every number of a test is its own.
func testStore(t *testing.T) (*db.DB, func(string, ...any)) {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := db.Migrate(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(context.Background(), query, args...); err != nil {
			t.Fatalf("%v: %s", err, query)
		}
	}
	clean := func() {
		exec(`TRUNCATE audit_events,audit_chunks,product_usage_days`)
		exec(`DELETE FROM product_usage_progress`)
		exec(`DELETE FROM teams WHERE team_id LIKE 'pu_%'`)
		exec(`DELETE FROM users WHERE workos_subject LIKE 'pu_%'`)
	}
	// Accounts other tests left behind signed up long ago, for the numbers here.
	exec(`UPDATE users SET created_at=now()-interval '400 days' WHERE created_at>now()-interval '190 days'`)
	clean()
	t.Cleanup(clean)
	return store, exec
}

const newUser = `INSERT INTO users(id,workos_subject,primary_email,status,created_at) VALUES($1,$1,$1||'@example.test',$2,now()-make_interval(days=>$3))`

func console(t *testing.T, store *db.DB, days int) posthogquery.Console {
	t.Helper()
	got, err := NewReader(store).Console(t.Context(), days)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestPostgresNumbersFromTheAuditLogAreTheSameOncePacked(t *testing.T) {
	store, exec := testStore(t)
	exec(newUser, "pu_new", "active", 20)
	exec(newUser, "pu_left", "active", 25)
	exec(newUser, "pu_old", "active", 100)
	exec(newUser, "pu_deleted", "deleted", 20)
	exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES('pu_team','pu_old',1,'t')`)
	n := 0
	event := func(actor, kind, resource, result, metadata string, daysAgo int) {
		n++
		exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata,created_at,result)
 VALUES($1,nullif($2,''),'user',$3,'test',$4,$5::jsonb,now()-make_interval(days=>$6),$7)`, fmt.Sprint("pu_", n), actor, kind, resource, metadata, daysAgo, result)
	}
	event("pu_new", "user.signed_in", "", "success", `{}`, 20)
	event("pu_new", "machine.set_up", "", "success", `{}`, 20)
	event("pu_new", "tunnel.started", "", "success", `{}`, 12)
	event("pu_left", "user.signed_in", "", "success", `{}`, 25)
	event("pu_left", "machine.added", "", "denied", `{}`, 25)
	event("pu_deleted", "tunnel.started", "", "success", `{}`, 20)
	event("pu_old", "vault.created", "", "success", `{}`, 40)
	event("", "plan.changed", "team:pu_team", "success", `{"state":"active","previous_state":"incomplete"}`, 15)
	event("", "plan.changed", "personal:pu_old", "success", `{"state":"active","previous_state":"past_due"}`, 45)
	event("", "plan.granted", "personal:pu_left", "success", `{"state":"active"}`, 45)

	event("", "plan.changed", "personal:pu_old", "success", `{"state":"active","previous_state":"paused"}`, 46)

	check := func(name string) {
		t.Helper()
		exec(`TRUNCATE product_usage_days`)
		exec(`DELETE FROM product_usage_progress`)
		for range 2 { // counting again adds nothing
			if err := Follow(t.Context(), store, keep); err != nil {
				t.Fatal(err)
			}
		}
		got := console(t, store, 30)
		if got.ActiveAccounts != 3 || got.Paid != (posthogquery.Pair{Value: 1}) || got.DailyActive.Value != 0 || got.WeeklyActive != (posthogquery.Pair{Previous: 1}) {
			t.Errorf("%s: %+v", name, got)
		}
		if len(got.Adoption) != 1 || got.Adoption[0] != (posthogquery.Count{Name: "tunnel", Count: 1}) {
			t.Errorf("%s: adoption %+v", name, got.Adoption)
		}
		if len(got.Funnel) != 3 || got.Funnel[0].Count != 2 || got.Funnel[1].Count != 1 || got.Funnel[2].Count != 1 {
			t.Errorf("%s: funnel %+v", name, got.Funnel)
		}
		if got.Retention != (posthogquery.Retention{Size: 2, Retained: 1}) {
			t.Errorf("%s: retention %+v", name, got.Retention)
		}
		var days int64
		for _, d := range got.Daily {
			days += d.Active
		}
		if len(got.Daily) != 30 || days != 4 {
			t.Errorf("%s: %d active days in %+v", name, days, got.Daily)
		}
	}
	check("rows")
	audittest.PackAll(t, store)
	var packed int
	if err := store.Pool().QueryRow(t.Context(), `SELECT coalesce(sum(event_count),0)::int FROM audit_chunks`).Scan(&packed); err != nil || packed != n {
		t.Fatalf("%d of %d events are packed (%v)", packed, n, err)
	}
	check("packed")

	// What is recorded later is counted, also an entry stored late, below the place already reached.
	event("pu_left", "recipe.created", "", "success", `{}`, 1)
	exec(`UPDATE product_usage_progress SET audit_sequence=(SELECT max(cursor_sequence) FROM audit_events)`)
	event("pu_left", "user.signed_in", "", "success", `{}`, 1)
	if err := Follow(t.Context(), store, keep); err != nil {
		t.Fatal(err)
	}
	if got := console(t, store, 7); got.ActiveAccounts != 1 || len(got.Adoption) != 1 || got.Adoption[0].Name != "recipe" {
		t.Errorf("a later event: %+v", got)
	}
}

func TestStartsPaying(t *testing.T) {
	for metadata, want := range map[string]bool{
		`{"state":"active","previous_state":"incomplete"}`:                       true,
		`{"state":"active","previous_state":"active","first_subscription":true}`: true, // an operator gave the plan before
		`{"state":"incomplete","previous_state":"","first_subscription":true}`:   false,
		`{"state":"active","previous_state":"paused"}`:                           false,
		`{"state":"active","previous_state":"active"}`:                           false,
	} {
		r := audit.Row{Metadata: metadata}
		r.EventType = "plan.changed"
		if startsPaying(r) != want {
			t.Errorf("%s: want %v", metadata, want)
		}
	}
}

func TestPostgresRecorderWritesOncePerHourAndKnowsWhoIsHere(t *testing.T) {
	store, exec := testStore(t)
	exec(newUser, "pu_a", "active", 1)
	exec(newUser, "pu_b", "active", 1)
	exec(newUser, "pu_gone", "deleted", 1)
	now := time.Now().UTC().Truncate(time.Hour).Add(-30 * time.Minute)
	r := NewRecorder(store)
	r.now = func() time.Time { return now }
	mark := func() {
		for range 3 {
			r.Mark("pu_a", "terminal")
			r.Mark("pu_a", Console)
			r.Mark("pu_gone", Console)
			r.Mark("", Console)
		}
	}
	mark()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if err := r.Flush(stopped); err == nil || len(r.pending) != 3 {
		t.Fatalf("a failed write lost what it had: %v, %d left", err, len(r.pending))
	}
	if err := r.FlushLast(stopped, func(context.Context) (bool, error) { return true, nil }); err != nil || len(r.pending) != 0 {
		t.Fatalf("the last write: %v, %d left", err, len(r.pending))
	}
	mark()
	if len(r.pending) != 2 { // the console of both; the terminal is written for this hour
		t.Fatalf("%d uses wait, want 2", len(r.pending))
	}
	now = time.Now()
	mark()
	r.Mark("pu_b", "exec")
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	var rows, hours, gone int
	if err := store.Pool().QueryRow(t.Context(), `SELECT count(*),sum(bit_count(hours::bit(32)))::int,count(*) FILTER (WHERE account_id='pu_gone') FROM product_usage_days WHERE feature='terminal' OR account_id='pu_gone'`).Scan(&rows, &hours, &gone); err != nil || hours != 2 || gone != 0 {
		t.Fatalf("%d rows, %d hours, %d of a deleted account (%v)", rows, hours, gone, err)
	}
	reader := NewReader(store)
	got, err := reader.Console(t.Context(), 7)
	if err != nil || got.Online != 1 || got.DailyActive.Value != 2 || len(got.Adoption) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	reader.now = func() time.Time { return now.Add(6 * time.Minute) }
	if got, err = reader.Console(t.Context(), 7); err != nil || got.Online != 0 {
		t.Fatalf("after six minutes %d are here (%v)", got.Online, err)
	}
	if _, err = reader.Console(t.Context(), 8); !errors.Is(err, posthogquery.ErrInvalid) {
		t.Fatalf("8 days: %v", err)
	}
	if _, err = reader.Site(t.Context(), 7); !errors.Is(err, posthogquery.ErrNotConfigured) {
		t.Fatalf("the website: %v", err)
	}
}

func TestPostgresNothingIsCountedWhilePostHogIsConnected(t *testing.T) {
	store, exec := testStore(t)
	store.SetEncryptionKey("a key")
	unset := func() { exec(`DELETE FROM installation_settings WHERE name='analytics'`) }
	unset()
	t.Cleanup(unset)
	exec(newUser, "pu_a", "active", 3)
	sources := analytics.Sources{PostHog: &posthogquery.Live{Current: func(ctx context.Context) (posthogquery.Config, error) { return analytics.Query(ctx, store) }}}
	r := NewRecorder(store)
	count := func(want string) {
		t.Helper()
		if err := r.Count(t.Context(), keep, sources.CountsOwn); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := store.Pool().QueryRow(t.Context(), `SELECT coalesce(string_agg(DISTINCT feature,' ' ORDER BY feature),'') FROM product_usage_days`).Scan(&got); err != nil || got != want {
			t.Fatalf("counted %q, want %q (%v)", got, want, err)
		}
	}
	r.Mark("pu_a", "terminal")
	count("active terminal")

	if _, err := analytics.Save(t.Context(), store, "pu_a", analytics.Input{PersonalKey: "phx_1",
		Settings: analytics.Settings{Host: "https://ph.example.test", ProjectID: "1"}}); err != nil {
		t.Fatal(err)
	}
	r.Mark("pu_a", "exec") // before the server has seen the change
	if err := r.FlushLast(t.Context(), sources.CountsOwn); err != nil {
		t.Fatal(err)
	}
	count("active terminal")
	r.Mark("pu_a", "exec")
	if len(r.pending) != 0 {
		t.Fatalf("%d uses are noted with PostHog connected", len(r.pending))
	}
	exec(`INSERT INTO audit_events(id,actor_user_id,actor_type,event_type,resource_type,resource_id,metadata,created_at,result)
 VALUES('pu_tunnel','pu_a','user','tunnel.started','test','','{}',now()-interval '1 hour','success')`)
	count("active terminal")
	store.SetEncryptionKey("another key") // a lost key is not a removed PostHog
	count("active terminal")

	if err := analytics.Remove(t.Context(), store, "pu_a"); err != nil {
		t.Fatal(err)
	}
	count("active terminal tunnel") // from the audit log
	r.Mark("pu_a", "exec")
	count("active exec terminal tunnel")
}

func TestPostgresAnEmptyServerHasEmptyNumbers(t *testing.T) {
	store, _ := testStore(t)
	if err := Follow(t.Context(), store, keep); err != nil {
		t.Fatal(err)
	}
	got := console(t, store, 90)
	if got.ActiveAccounts != 0 || len(got.Daily) != 90 || got.Weekly == nil || got.Adoption == nil || got.Funnel == nil {
		t.Fatalf("%+v", got)
	}
}

// 20,000 people over 180 days, a quarter of them each day: about two million rows.
func TestPostgresNumbersOfALargeServer(t *testing.T) {
	if testing.Short() {
		t.Skip("large")
	}
	store, exec := testStore(t)
	exec(`INSERT INTO users(id,workos_subject,primary_email,status,created_at)
 SELECT 'pu_'||g,'pu_'||g,'pu_'||g||'@example.test','active',now()-make_interval(days=>g%180) FROM generate_series(1,20000) g`)
	exec(`INSERT INTO product_usage_days(feature,day,account_id,hours,seen_at)
 SELECT f,(now() AT TIME ZONE 'UTC')::date-d,'pu_'||g,(1<<24)-1,now()-make_interval(days=>d)
 FROM generate_series(0,179) d,generate_series(1,20000) g,unnest(ARRAY['active','terminal']) f WHERE (g+d)%4=0`)
	exec(`ANALYZE product_usage_days`)
	exec(`ANALYZE users`)
	start := time.Now()
	got := console(t, store, 90)
	took := time.Since(start)
	t.Logf("the numbers of 90 days took %s", took)
	if took > 10*time.Second {
		t.Errorf("the numbers took %s", took)
	}
	if got.ActiveAccounts != 20000 || got.WeeklyActive != (posthogquery.Pair{Value: 20000, Previous: 20000}) || got.Daily[50].Active != 5000 || got.Adoption[0].Count != 20000 {
		t.Errorf("%+v", got)
	}
	// Writing and pruning use an index too.
	for name, query := range map[string]string{
		"online": `SELECT count(DISTINCT account_id) FROM product_usage_days WHERE feature='console' AND day>=current_date AND seen_at>=now()`,
		"prune":  `SELECT ctid FROM product_usage_days WHERE day<current_date-200 LIMIT 500`,
		"erase":  `DELETE FROM product_usage_days WHERE account_id='pu_1'`,
	} {
		rows, err := store.Pool().Query(t.Context(), `EXPLAIN `+query)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&plan, line)
		}
		rows.Close()
		if strings.Contains(plan.String(), "Seq Scan") {
			t.Errorf("%s reads the whole table:\n%s", name, plan.String())
		}
	}
}

// The measure other analytics programs were compared by: 100,000 events of 1,000 people over 30 days, spread evenly, so that few
// of them fall into the same row. Written as the server does, every ten minutes instead of every 30 seconds.
func TestPostgresSizeAndTimeOf100000Events(t *testing.T) {
	if testing.Short() {
		t.Skip("large")
	}
	store, exec := testStore(t)
	exec(`INSERT INTO users(id,workos_subject,primary_email,status,created_at)
 SELECT 'user_01J'||lpad(g::text,23,'0'),'pu_'||g,'pu_'||g||'@example.test','active',now()-make_interval(days=>g%60) FROM generate_series(1,1000) g`)
	const events, step = 100_000, 10 * time.Minute
	features := append([]string{Console}, posthogquery.AdoptionFeatures...)
	random := rand.New(rand.NewPCG(1, 2))
	r := NewRecorder(store)
	start, period, writing := time.Now().Add(-30*24*time.Hour), 30*24*time.Hour, time.Now()
	flushed := start
	for i := range events {
		at := start.Add(period / events * time.Duration(i))
		r.now = func() time.Time { return at }
		r.Mark(fmt.Sprintf("user_01J%023d", 1+random.IntN(1000)), features[random.IntN(len(features))])
		if at.Sub(flushed) >= step || i == events-1 {
			if err := r.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			flushed = at
		}
	}
	wrote := time.Since(writing)
	var rows, table, indexes, total int64
	if err := store.Pool().QueryRow(t.Context(), `SELECT (SELECT count(*) FROM product_usage_days),pg_table_size(c),pg_indexes_size(c),pg_total_relation_size(c)
 FROM (SELECT 'product_usage_days'::regclass AS c) t`).Scan(&rows, &table, &indexes, &total); err != nil {
		t.Fatal(err)
	}
	exec(`ANALYZE product_usage_days`)
	exec(`ANALYZE users`)
	var took []time.Duration
	for range 3 {
		began := time.Now()
		if got := console(t, store, 30); got.ActiveAccounts != 1000 {
			t.Fatalf("%d active accounts, want 1000", got.ActiveAccounts)
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	t.Logf("%d events of %d features: %d rows, table %d + indexes %d = %d bytes, %d per event; the whole page of 30 days (all its queries) took %s (median of %v); writing took %s",
		events, len(features), rows, table, indexes, total, total/events, took[1], took, wrote)
	if total > events*1024 {
		t.Errorf("an event takes %d bytes", total/events)
	}
}
