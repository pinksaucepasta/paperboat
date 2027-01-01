package activity

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The queries and the decoding from before chunks, over audit_reference: an unpacked copy of the log.
const oldEventsSQL = `WITH events AS (SELECT * FROM audit_reference WHERE activity_workspace_id=$1 AND event_type<>ALL($16::text[]))
 SELECT id,created_at,event_type,actor_type,coalesce(actor_user_id,''),coalesce(actor_email,''),coalesce(actor_token_id,''),
  resource_type,resource_id,coalesce(activity_target_name,''),coalesce(activity_machine_id,''),coalesce(activity_machine_name,''),
  result,coalesce(reason,''),coalesce(client_ip,''),coalesce(user_agent,''),metadata,cursor_sequence,coalesce(targets::text,'[]'),coalesce(changes::text,'[]'),coalesce(request_id,'')
 FROM events WHERE created_at>=now()-make_interval(secs=>$2)
  AND ($3::bigint=0 OR cursor_sequence<$3)
  AND ($4='' OR activity_machine_id=$4 OR actor_type<>'admin' AND EXISTS(SELECT 1 FROM jsonb_array_elements(targets) t WHERE t->>'type'='machine' AND t->>'id'=$4))
  AND ($5='' OR ($5='other')<>(event_type=ANY($14::text[])))
  AND ($6='' OR event_type=ANY($15::text[]) OR strpos(lower(event_type||' '||coalesce(activity_target_name,'')||' '||CASE WHEN actor_type='admin' THEN 'Paperboat' ELSE coalesce(actor_email,'') END),lower($6))>0)
  AND ($7='' OR actor_type<>'admin' AND (actor_user_id=$7 OR lower(actor_email)=lower($7) OR actor_token_id=$7))
  AND ($8='' OR EXISTS(SELECT 1 FROM unnest(string_to_array($8,',')) a WHERE event_type=a OR starts_with(event_type,a||'.')))
  AND ($9='' OR resource_id=$9 OR activity_machine_id=$9 OR actor_type<>'admin' AND EXISTS(SELECT 1 FROM jsonb_array_elements(targets) t WHERE t->>'id'=$9))
  AND ($10='' OR result=$10)
  AND ($11::timestamptz IS NULL OR created_at>=$11)
  AND ($12::timestamptz IS NULL OR created_at<$12)
  AND ($17='' OR metadata->>'access_session_id'=$17)
 ORDER BY cursor_sequence DESC LIMIT $13`

func oldDecode(rows interface{ Scan(...any) error }, ws string) (Event, error) {
	event := Event{Workspace: ws}
	var machine Machine
	var actorType string
	var metadata []byte
	var actorToken, targets, changes, requestID string
	if err := rows.Scan(&event.ID, &event.OccurredAt, &event.Action, &actorType, &event.Actor.ID, &event.Actor.Email, &actorToken,
		&event.Target.Kind, &event.Target.ID, &event.Target.Name, &machine.ID, &machine.Name,
		&event.Result, &event.Reason, &event.IP, &event.UserAgent, &metadata, &event.sequence, &targets, &changes, &requestID); err != nil {
		return event, err
	}
	// actor_token_id holds an API token id (apitok_…) or a recipe id (recipe_…).
	if strings.HasPrefix(actorToken, "recipe_") {
		event.Actor.RecipeID = actorToken
	} else {
		event.Actor.TokenID = actorToken
	}
	kind := audit.Describe(event.Action)
	event.Area, event.Phrase = kind.Area, kind.Phrase
	event.Actor.Kind = actorKind(actorType, actorToken)
	if event.Actor.Kind == "system" {
		event.Actor = Actor{Kind: "system"}
	}
	switch event.Target.Kind {
	case "user_machine", "machine_access":
		event.Target.Kind = "machine"
	}
	if machine.ID != "" {
		event.Machine = &machine
	}
	var raw map[string]any
	if json.Unmarshal(metadata, &raw) == nil {
		event.RequestID, _ = raw["request_id"].(string)
	}
	event.RequestID = cmp.Or(event.RequestID, requestID)
	event.Details = teams.ProjectActivityMetadata(raw)
	delete(event.Details, "request_id")
	var about []audit.Target
	if err := errors.Join(json.Unmarshal([]byte(targets), &about), json.Unmarshal([]byte(changes), &event.Changes)); err != nil {
		return event, err
	}
	for _, t := range about {
		event.Targets = append(event.Targets, Target{Kind: t.Type, ID: t.ID, Name: t.Name})
	}
	if len(event.Changes) == 0 {
		event.Changes = nil
	}
	if event.Actor.Kind == "operator" { // a customer never sees who, from where, or what exactly
		event.Actor, event.IP, event.UserAgent, event.RequestID, event.Targets, event.Changes, event.Details = Actor{Kind: "operator"}, "", "", "", nil, nil, map[string]any{}
	}
	return event, nil
}

func (f *packedFixture) old(ws string, retention time.Duration, before int64, q Query, limit int) []Event {
	f.t.Helper()
	types := []string{}
	if q.Area != "" {
		types = audit.TypesIn(q.Area)
	}
	when := func(t time.Time) any {
		if t.IsZero() {
			return nil
		}
		return t
	}
	return f.oldRows(ws, oldEventsSQL, ws, retention.Seconds(), before, q.MachineID, q.Area, q.Search, q.Actor, q.Action, q.Target, q.Result, when(q.Since), when(q.Until), limit, types, append([]string{}, audit.TypesSaying(q.Search)...), audit.TypesIn(audit.Operators), q.AccessSession)
}

func (f *packedFixture) oldRows(ws, query string, args ...any) []Event {
	f.t.Helper()
	rows, err := f.store.Pool().Query(f.t.Context(), query, args...)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		e, err := oldDecode(rows, ws)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		f.t.Fatal(err)
	}
	return out
}

type packedFixture struct {
	t           testing.TB
	store       *db.DB
	service     *Service
	owner, team string
	accounts    []string
	log         audittest.Log
}

// newPackedFixture fills the log with days of events of a team, two personal workspaces (Free and Pro) and none, and keeps
// the unpacked copy.
func newPackedFixture(t *testing.T, events, days int) *packedFixture {
	f := &packedFixture{t: t, store: openTestStore(t), owner: "pk_owner", team: "pk-team", accounts: []string{"pk_owner", "pk_pro", "pk_guest"}}
	f.service = New(f.store, config.Default().Business)
	f.exec(`TRUNCATE audit_events,audit_chunks`)
	f.exec(`INSERT INTO users(id,workos_subject,primary_email,status) SELECT a,a,a||'@example.test','active' FROM unnest($1::text[]) a ON CONFLICT DO NOTHING`, f.accounts)
	f.exec(`INSERT INTO billing_workspaces(id,user_id,state,quantity,period_start,period_end) VALUES('personal:pk_pro','pk_pro','active',1,now()-interval '1 day',now()+interval '29 days') ON CONFLICT(id) DO UPDATE SET state='active',period_end=EXCLUDED.period_end`)
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Packed team') ON CONFLICT DO NOTHING`, f.team, f.owner)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'member',true) ON CONFLICT DO NOTHING`, f.team, f.owner)
	f.log = audittest.Log{Workspaces: []string{"team:" + f.team, "personal:pk_owner", "personal:pk_pro", ""}, Accounts: f.accounts, Events: events, Days: days}
	f.log.Seed(t, f.store)
	f.exec(`DROP TABLE IF EXISTS audit_reference`)
	f.exec(`CREATE TABLE audit_reference AS SELECT * FROM audit_events`)
	f.exec(`CREATE INDEX ON audit_reference(activity_workspace_id,cursor_sequence)`)
	f.exec(`ANALYZE audit_reference`)
	t.Cleanup(func() {
		_, _ = f.store.SQL().ExecContext(context.Background(), `TRUNCATE audit_events,audit_chunks; DROP TABLE IF EXISTS audit_reference`)
	})
	return f
}

func (f *packedFixture) exec(query string, args ...any) {
	f.t.Helper()
	if _, err := f.store.SQL().ExecContext(context.Background(), query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *packedFixture) count(query string, args ...any) (n int) {
	f.t.Helper()
	if err := f.store.SQL().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// sameLog checks that every event is stored exactly once, unchanged, as a row or in a chunk.
func (f *packedFixture) sameLog() {
	f.t.Helper()
	seen := map[int64]string{}
	add := func(e audit.Row) {
		if _, twice := seen[e.Sequence]; twice {
			f.t.Fatalf("event %d is stored twice", e.Sequence)
		}
		e.CreatedAt = e.CreatedAt.UTC()
		seen[e.Sequence] = fmt.Sprintf("%+v", e)
	}
	if err := f.store.InReadOnlySnapshot(f.t.Context(), func(ctx context.Context, tx *db.Tx) error {
		clear(seen)
		if err := (audit.Read{}).PackedTx(ctx, tx, add); err != nil {
			return err
		}
		packed := len(seen)
		all, err := audit.Read{}.PageTx(ctx, tx, 10_000_000)
		if err != nil {
			return err
		}
		if len(all) < packed {
			return fmt.Errorf("%d events in all, %d in chunks", len(all), packed)
		}
		clear(seen)
		for _, e := range all {
			add(e)
		}
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	rows, err := f.store.SQL().QueryContext(f.t.Context(), `SELECT cursor_sequence,id,event_type,metadata::text,coalesce(actor_email,''),coalesce(idempotency_key,'') FROM audit_reference`)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var sequence int64
		var part [5]string
		if err := rows.Scan(&sequence, &part[0], &part[1], &part[2], &part[3], &part[4]); err != nil {
			f.t.Fatal(err)
		}
		n++
		for _, p := range part {
			if !strings.Contains(seen[sequence], p) {
				f.t.Fatalf("event %d is lost or changed", sequence)
			}
		}
	}
	if err := rows.Err(); err != nil || n != len(seen) {
		f.t.Fatalf("%d events stored, want %d (%v)", len(seen), n, err)
	}
}

// pages reads q a page at a time. Read-only: thousands of serializable lists beside the other packages' tests exhaust the
// predicate locks of a small test server.
func (f *packedFixture) pages(ws string, own *audit.Own, retention time.Duration, q Query, limit int) []Event {
	f.t.Helper()
	out := []Event{}
	for before := int64(0); ; {
		var page []audit.Row
		if err := f.store.InReadOnlySnapshot(f.t.Context(), func(ctx context.Context, tx *db.Tx) (err error) {
			page, err = q.read(ws, own, retention, before).PageTx(ctx, tx, limit)
			return err
		}); err != nil {
			f.t.Fatal(err)
		}
		for _, e := range page {
			out = append(out, view(e, ws))
		}
		if len(page) < limit {
			return out
		}
		before = page[limit-1].Sequence
	}
}

// lists reads the whole log of a workspace as a person does.
func (f *packedFixture) lists(account string, scope workspace.Scope, limit int) []Event {
	f.t.Helper()
	out := []Event{}
	for q := (Query{Limit: limit}); ; {
		page, err := f.service.List(f.t.Context(), account, scope, q)
		if err != nil {
			f.t.Fatal(err)
		}
		out = append(out, page.Items...)
		if q.Cursor = page.NextCursor; q.Cursor == "" {
			return out
		}
	}
}

func asJSON(t testing.TB, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// queries is one of every filter, then random combinations of them.
func (f *packedFixture) queries(random int) []Query {
	day := func(n int) time.Time { return time.Now().Add(-time.Duration(n) * 24 * time.Hour) }
	var tunnel string
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT resource_id FROM audit_reference WHERE resource_type='tunnel' AND activity_workspace_id=$1 ORDER BY cursor_sequence LIMIT 1 OFFSET 40`, "team:"+f.team).Scan(&tunnel); err != nil {
		f.t.Fatal(err)
	}
	var session string
	if err := f.store.SQL().QueryRowContext(f.t.Context(), `SELECT metadata->>'access_session_id' FROM audit_reference WHERE event_type='machine.access_started' AND activity_workspace_id=$1 ORDER BY cursor_sequence LIMIT 1 OFFSET 40`, "team:"+f.team).Scan(&session); err != nil {
		f.t.Fatal(err)
	}
	values := map[string][]string{
		"session": {session, "access_none"},
		"machine": {audittest.Machine(1), "machine_none"}, "area": audit.Areas, "result": {"success", "denied"},
		"search": {"ÉMILE", "αθηνα", "Über", "started build", "person.1@", "100%", "_", `\`, "ACCESS", "nothing like it", "staff@", "paperboat", "https://p-0"},
		"actor":  {"pk_owner", "PERSON.1@example.TEST", audittest.Token(1), audittest.Token(2), "PK_OWNER", "nobody", "staff@example.test"},
		"action": {"machine", "machine.access_started", "machine.access", "tunnel,member.left", "test", "machine.replaced,user.signed_in"},
		"target": {audittest.Machine(3), tunnel, "none"},
	}
	set := func(q *Query, kind, v string) {
		*map[string]*string{"machine": &q.MachineID, "area": &q.Area, "result": &q.Result, "search": &q.Search, "actor": &q.Actor, "action": &q.Action, "target": &q.Target, "session": &q.AccessSession}[kind] = v
	}
	out := []Query{{}, {Since: day(40)}, {Until: day(20)}, {Since: day(300), Until: day(9)}, {Since: day(12), Until: day(10)}}
	kinds := []string{"machine", "area", "result", "search", "actor", "action", "target", "session"}
	for _, kind := range kinds {
		for _, v := range values[kind] {
			var q Query
			set(&q, kind, v)
			out = append(out, q)
		}
	}
	kinds = kinds[:len(kinds)-1] // a session has one or two events: with another filter it is mostly none
	r := rand.New(rand.NewSource(2))
	for range random {
		var q Query
		for _, kind := range kinds {
			if r.Intn(4) == 0 {
				set(&q, kind, values[kind][r.Intn(len(values[kind]))])
			}
		}
		if from := r.Intn(400); r.Intn(2) == 0 {
			q.Since, q.Until = day(from), day(r.Intn(from+1))
		}
		out = append(out, q)
	}
	return out
}

// Every list, filter, search, page, export and stream answers from rows and chunks what it answered from rows alone.
func TestPackedLogAnswersLikeTheRowsOnPostgres(t *testing.T) {
	f := newPackedFixture(t, 1700, 400)
	ctx := t.Context()
	check := func(stage string, random int) {
		t.Helper()
		r := rand.New(rand.NewSource(3))
		for _, w := range []struct {
			account string
			scope   workspace.Scope
			days    int
		}{{f.owner, workspace.Scope{ID: f.team, TeamID: f.team}, 365}, {"pk_owner", workspace.Scope{ID: "personal"}, 30}, {"pk_pro", workspace.Scope{ID: "personal"}, 90}} {
			ws := WorkspaceID(w.account, w.scope)
			retention := time.Duration(w.days) * 24 * time.Hour
			for _, q := range f.queries(random) {
				want := f.old(ws, retention, 0, q, 1_000_000)
				limit := 1 + len(want)/20 + r.Intn(100)
				got := f.pages(ws, nil, retention, q, limit)
				// A reader held to their own sees of it what they did and what happened on their machines.
				own := &audit.Own{Account: "pk_guest", Machines: []string{audittest.Machine(2), audittest.Machine(4)}, Since: []time.Time{time.Unix(0, 0), time.Now().Add(-time.Duration(w.days/3) * 24 * time.Hour)}}
				theirs := slices.DeleteFunc(slices.Clone(want), func(e Event) bool {
					return e.Actor.ID != own.Account && (e.Machine == nil || e.Machine.ID != own.Machines[0] && (e.Machine.ID != own.Machines[1] || e.OccurredAt.Before(own.Since[1])))
				})
				if limited := f.pages(ws, own, retention, q, limit); asJSON(t, limited) != asJSON(t, theirs) {
					t.Fatalf("%s: %s %+v: a limited reader gets %d events, want %d", stage, ws, q, len(limited), len(theirs))
				}
				if q == (Query{}) { // the list leaves out what is written per connection
					got = f.lists(w.account, w.scope, limit)
					automatic := audit.TypesIn(audit.Automatic)
					want = slices.DeleteFunc(want, func(e Event) bool { return e.Result != audit.ResultDenied && slices.Contains(automatic, e.Action) })
				}
				if a, b := asJSON(t, got), asJSON(t, want); a != b {
					at := 0
					for at < len(got) && at < len(want) && asJSON(t, got[at]) == asJSON(t, want[at]) {
						at++
					}
					t.Fatalf("%s: %s %+v: %d events, want %d; they differ at %d:\n%s\n%s", stage, ws, q, len(got), len(want), at, asJSON(t, got[at:min(at+1, len(got))]), asJSON(t, want[at:min(at+1, len(want))]))
				}
			}
		}
		// The export, in both forms.
		for _, format := range Formats {
			q := Query{Search: "started"}
			var got, want bytes.Buffer
			if err := f.service.Export(ctx, f.owner, workspace.Scope{ID: f.team, TeamID: f.team}, q, format, &got); err != nil {
				t.Fatal(err)
			}
			out := NewEncoder(format, &want, false)
			for _, e := range f.old("team:"+f.team, 365*24*time.Hour, 0, q, 1_000_000) {
				if err := out.Event(e); err != nil {
					t.Fatal(err)
				}
			}
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want.Bytes()) {
				t.Fatalf("%s: the %s export differs", stage, format)
			}
		}
		// The exports are events themselves; the copy does not have them.
		f.exec(`ALTER TABLE audit_events DISABLE TRIGGER audit_events_append_only`)
		f.exec(`DELETE FROM audit_events WHERE cursor_sequence>(SELECT max(cursor_sequence) FROM audit_reference)`)
		f.exec(`ALTER TABLE audit_events ENABLE TRIGGER audit_events_append_only`)
		// The stream, from the start of the log.
		want := f.old("team:"+f.team, 10*365*24*time.Hour, 0, Query{}, 1_000_000)
		slices.Reverse(want)
		var got []Event
		for after := int64(0); ; {
			events, err := f.service.Since(ctx, "team:"+f.team, after, 700, 30*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if len(events) == 0 {
				break
			}
			got = append(got, events...)
			after = events[len(events)-1].Sequence()
		}
		if asJSON(t, got) != asJSON(t, want) {
			t.Fatalf("%s: the stream has %d events, want %d, or they differ", stage, len(got), len(want))
		}
	}
	check("rows alone", 10)
	latest, err := f.service.Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Half packed: some chunks, and the rest of the old events still rows.
	if n, err := f.service.Pack(ctx); err != nil || n == 0 {
		t.Fatalf("packed %d, %v", n, err)
	}
	check("half packed", 10)
	audittest.PackAll(t, f.store)
	if rows, chunks := f.count(`SELECT count(*) FROM audit_events WHERE created_at<now()-interval '15 days' AND event_type NOT IN ('machine.replaced','machine.deleted','server.removed','bandwidth.limit_reached')`),
		f.count(`SELECT count(*) FROM audit_chunks`); rows != 0 || chunks < 5 {
		t.Fatalf("%d old rows are left beside %d chunks", rows, chunks)
	}
	check("packed", 25)
	// With no row left the end of the log is the last chunk's.
	f.exec(`TRUNCATE audit_events`)
	if end, err := f.service.Latest(ctx); err != nil || end == 0 || end > latest {
		t.Fatalf("the log ends at %d, %v; want at most %d", end, err, latest)
	}
}

// A server that dies while it packs leaves the log as it was; the next one packs it.
func TestPackSurvivesACrashOnPostgres(t *testing.T) {
	f := newPackedFixture(t, 700, 60)
	f.exec(`CREATE FUNCTION paperboat.pk_die() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(60); RETURN OLD; END $$`)
	f.exec(`CREATE TRIGGER pk_die BEFORE DELETE ON audit_events FOR EACH ROW WHEN (OLD.cursor_sequence%50=0) EXECUTE FUNCTION paperboat.pk_die()`)
	dying, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if n, err := f.service.Pack(dying); err == nil || n != 0 {
		t.Fatalf("packed %d, %v; want the crash", n, err)
	}
	f.exec(`DROP TRIGGER pk_die ON audit_events`)
	f.exec(`DROP FUNCTION paperboat.pk_die()`)
	if n := f.count(`SELECT count(*) FROM audit_chunks`); n != 0 {
		t.Fatalf("%d chunks were left behind", n)
	}
	f.sameLog()
	audittest.PackAll(t, f.store)
	f.sameLog()
}

// Several servers may pack at once, while others write.
func TestSeveralPackersOnPostgres(t *testing.T) {
	f := newPackedFixture(t, 2500, 120)
	done := make(chan error)
	for range 4 {
		go func() {
			var err error
			for range 40 {
				if _, err = f.service.Pack(t.Context()); err != nil {
					break
				}
			}
			done <- err
		}()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	audittest.PackAll(t, f.store)
	f.sameLog()
	if n := f.count(`SELECT count(*) FROM audit_chunks a JOIN audit_chunks b ON a.id<b.id AND a.workspace_id=b.workspace_id AND a.first_sequence<=b.last_sequence AND b.first_sequence<=a.last_sequence`); n != 0 {
		t.Fatalf("%d pairs of chunks overlap", n)
	}
}

// Retention drops expired chunks and trims the expired events off the others, by each workspace's plan of the day. Nothing
// else can change a chunk.
func TestRetentionReachesChunksOnPostgres(t *testing.T) {
	f := newPackedFixture(t, 2600, 400)
	audittest.PackAll(t, f.store)
	for name, query := range map[string]string{
		"delete":        `DELETE FROM audit_chunks`,
		"update":        `UPDATE audit_chunks SET events='x'`,
		"prune a young": `DELETE FROM audit_chunks WHERE last_at>now()-interval '29 days'`,
	} {
		if err := f.store.InReadCommittedTx(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			if strings.HasPrefix(name, "prune") {
				if _, err := tx.Exec(ctx, `SELECT set_config('paperboat.audit_prune','on',true)`); err != nil {
					return err
				}
			}
			_, err := tx.Exec(ctx, query)
			return err
		}); err == nil {
			t.Fatalf("%s chunk: the database allowed it", name)
		}
	}
	prune := func() {
		t.Helper()
		for range 200 {
			before := f.count(`SELECT count(*)::int+coalesce(sum(event_count),0)::int FROM audit_chunks`)
			n, err := f.service.Prune(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if n == 0 && before == f.count(`SELECT count(*)::int+coalesce(sum(event_count),0)::int FROM audit_chunks`) {
				return
			}
		}
		t.Fatal("retention never ends")
	}
	kept := func(ws string, days int) {
		t.Helper()
		var got []int64
		if err := f.store.InReadOnlySnapshot(t.Context(), func(ctx context.Context, tx *db.Tx) error {
			got = nil
			rows, err := audit.Read{}.PageTx(ctx, tx, 100_000)
			for _, e := range rows {
				if e.Workspace == ws {
					got = append(got, e.Sequence)
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		inside := f.count(`SELECT count(*) FROM audit_reference WHERE coalesce(activity_workspace_id,'')=$1 AND created_at>=now()-make_interval(days=>$2)`, ws, days)
		late := f.count(`SELECT count(*) FROM audit_reference WHERE coalesce(activity_workspace_id,'')=$1 AND created_at>=now()-make_interval(days=>$2,mins=>1)`, ws, days+1)
		if len(got) < inside || len(got) > late || inside == 0 {
			t.Fatalf("%q keeps %d events; %d are inside its %d days, %d with the day an expired one may stay", ws, len(got), inside, days, late)
		}
	}
	prune()
	kept("team:"+f.team, 365)
	kept("", 365)
	kept("personal:pk_pro", 90)
	kept("personal:pk_owner", 30)
	f.exec(`UPDATE billing_workspaces SET state='canceled',period_end=now()-interval '1 hour' WHERE id='personal:pk_pro'`)
	prune()
	kept("personal:pk_pro", 30)
	kept("team:"+f.team, 365)
}

// A time an admin sets holds at the next prune of any server process, and a setting that cannot be read deletes nothing.
func TestPruneFollowsTheLogDaysOfThePanel(t *testing.T) {
	f := newPackedFixture(t, 400, 200)
	own := config.Default().WithoutPlans().Business
	f.service = New(f.store, own)
	set := func(value string) {
		f.exec(`INSERT INTO installation_settings(name,value,updated_by) VALUES('log_days',$1::jsonb,'operator_1') ON CONFLICT(name) DO UPDATE SET value=excluded.value`, value)
	}
	t.Cleanup(func() { f.exec(`DELETE FROM installation_settings WHERE name='log_days'`) })
	prune := func() error {
		for {
			if n, err := f.service.Prune(f.t.Context()); err != nil || n == 0 {
				return err
			}
		}
	}
	older := func(days int) int {
		return f.count(`SELECT count(*) FROM audit_events WHERE created_at<now()-make_interval(days=>$1)`, days)
	}
	if err := prune(); err != nil || older(100) == 0 {
		t.Fatalf("365 days keep everything: %v, %d left", err, older(100))
	}
	set(`"broken"`)
	if err := prune(); err == nil || older(100) == 0 {
		t.Fatalf("an unreadable setting: %v, %d left", err, older(100))
	}
	set(`{"audit_days":100,"network_days":30}`)
	if err := prune(); err != nil || older(100) != 0 || older(60) == 0 {
		t.Fatalf("100 days: %v, %d and %d left", err, older(100), older(60))
	}
}
