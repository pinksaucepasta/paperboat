//go:build load

package activity

import (
	"context"
	"fmt"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/audit/audittest"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// Bytes and read times of the log as it was (one row and eleven indexes per event) and as it is, for four busy workspaces
// (700 events a day, a year) and for quiet ones (6 a day). Tag load; an isolated database only.
func TestLoadPackedAuditLogOnPostgres(t *testing.T) {
	t.Run("busy", func(t *testing.T) {
		f := newPackedFixture(t, 250_000, 365)
		f.measureSize()
		f.measureReads()
	})
	t.Run("quiet", func(t *testing.T) {
		f := newPackedFixture(t, 1, 1)
		f.exec(`TRUNCATE audit_events,audit_chunks,audit_reference`)
		// 16 days: what the worker finds when their oldest event is due, a chunk of about a week each.
		quiet := audittest.Log{Accounts: f.accounts, Events: 90, Days: 16}
		for i := range 4000 {
			quiet.Workspaces = append(quiet.Workspaces, fmt.Sprintf("team:quiet-%d", i))
		}
		quiet.Seed(t, f.store)
		f.exec(`INSERT INTO audit_reference SELECT * FROM audit_events ORDER BY cursor_sequence`)
		f.measureSize()
	})
}

func (f *packedFixture) measureSize() {
	f.t.Helper()
	f.exec(`ALTER TABLE audit_reference ALTER id SET NOT NULL, ADD PRIMARY KEY (id)`)
	for _, index := range []string{`UNIQUE INDEX ON audit_reference(cursor_sequence)`, `UNIQUE INDEX ON audit_reference(event_type,resource_type,resource_id,idempotency_key) WHERE idempotency_key IS NOT NULL`,
		`INDEX ON audit_reference(resource_id,resource_type,idempotency_key)`, `INDEX ON audit_reference(actor_user_id,cursor_sequence DESC) WHERE actor_user_id IS NOT NULL`,
		`INDEX ON audit_reference(event_type,cursor_sequence DESC)`, `INDEX ON audit_reference(created_at,id)`, `INDEX ON audit_reference(account_id,cursor_sequence DESC)`,
		`INDEX ON audit_reference(created_at,id) WHERE activity_workspace_id LIKE 'personal:%'`, `INDEX ON audit_reference(resource_type,resource_id)`} {
		f.exec(`CREATE ` + index)
	}
	f.exec(`VACUUM ANALYZE audit_reference`)
	events := f.count(`SELECT count(*) FROM audit_reference`)
	f.t.Logf("before: %d events, %d B each (row %d, indexes %d)", events, f.count(`SELECT pg_total_relation_size('audit_reference')`)/events,
		f.count(`SELECT pg_table_size('audit_reference')`)/events, f.count(`SELECT pg_indexes_size('audit_reference')`)/events)
	started := time.Now()
	audittest.PackAll(f.t, f.store)
	took := time.Since(started)
	f.exec(`VACUUM FULL audit_events`)
	f.exec(`VACUUM ANALYZE audit_events`)
	f.exec(`VACUUM ANALYZE audit_chunks`)
	rows, packed, chunks := f.count(`SELECT count(*) FROM audit_events`), f.count(`SELECT sum(event_count) FROM audit_chunks`), f.count(`SELECT count(*) FROM audit_chunks`)
	f.t.Logf("after, recent: %d rows, %d B each (row %d, indexes %d)", rows, f.count(`SELECT pg_total_relation_size('audit_events')`)/rows, f.count(`SELECT pg_table_size('audit_events')`)/rows, f.count(`SELECT pg_indexes_size('audit_events')`)/rows)
	f.t.Logf("after, packed: %d events in %d chunks, %.1f B each (compressed events %.1f, terms %.1f, indexes %.1f); packed %d events a second", packed, chunks,
		float64(f.count(`SELECT pg_total_relation_size('audit_chunks')`))/float64(packed), float64(f.count(`SELECT sum(octet_length(events)) FROM audit_chunks`))/float64(packed),
		float64(f.count(`SELECT sum(pg_column_size(terms)) FROM audit_chunks`))/float64(packed), float64(f.count(`SELECT pg_indexes_size('audit_chunks')`))/float64(packed), int(float64(packed)/took.Seconds()))
	f.t.Logf("together: %d B an event", f.count(`SELECT pg_total_relation_size('audit_events')+pg_total_relation_size('audit_chunks')`)/events)
	for _, table := range []string{"audit_reference", "audit_events", "audit_chunks"} {
		f.t.Logf("%s", f.indexSizes(table))
	}
}

func (f *packedFixture) indexSizes(table string) (out string) {
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT $1||': '||string_agg(indexrelname||' '||pg_relation_size(indexrelid),', ') FROM pg_stat_user_indexes WHERE relname=$1::text`, table).Scan(&out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f *packedFixture) measureReads() {
	const year = 365 * 24 * time.Hour
	ws := "team:" + f.team
	middle := int64(f.count(`SELECT cursor_sequence FROM audit_reference WHERE activity_workspace_id=$1 ORDER BY cursor_sequence LIMIT 1 OFFSET 125000`, ws))
	var preview string
	if err := f.store.SQL().QueryRowContext(context.Background(), `SELECT resource_id FROM audit_reference WHERE resource_type='preview_lease' AND activity_workspace_id=$1 ORDER BY cursor_sequence LIMIT 1 OFFSET 20000`, ws).Scan(&preview); err != nil {
		f.t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		before int64
		q      Query
		own    *audit.Own
	}{
		{"first page", 0, Query{}, nil}, {"page from half a year ago", middle, Query{}, nil}, {"search, no match in a year", 0, Query{Search: "nothing like it"}, nil}, {"search, many matches", 0, Query{Search: "émile"}, nil},
		{"search, half a year ago", middle, Query{Search: "émile"}, nil}, {"machine", 0, Query{MachineID: audittest.Machine(3)}, nil}, {"person", 0, Query{Actor: "person.1@example.test"}, nil},
		{"unknown person", 0, Query{Actor: "nobody"}, nil}, {"action", 0, Query{Action: "machine.access_started"}, nil}, {"rare action", 0, Query{Action: "member.left"}, nil}, {"area", 0, Query{Area: "billing"}, nil},
		{"denied", 0, Query{Result: "denied"}, nil}, {"one old preview", 0, Query{Target: preview}, nil}, {"three old days", 0, Query{Since: time.Now().Add(-203 * 24 * time.Hour), Until: time.Now().Add(-200 * 24 * time.Hour)}, nil},
		{"a member's own", 0, Query{}, &audit.Own{Account: "nobody", Machines: []string{audittest.Machine(3)}, Since: []time.Time{time.Unix(0, 0)}}},
		{"a member with nothing", 0, Query{}, &audit.Own{Account: "nobody", Machines: []string{}, Since: []time.Time{}}},
	} {
		var before, after []time.Duration
		var old []Event
		var now []audit.Row
		for range 7 {
			started := time.Now()
			if err := f.store.InTx(f.t.Context(), func(context.Context, *db.Tx) error { old = f.old(ws, year, c.before, c.q, 51); return nil }); err != nil {
				f.t.Fatal(err)
			}
			before = append(before, time.Since(started))
			started = time.Now()
			if err := f.store.InTx(f.t.Context(), func(ctx context.Context, tx *db.Tx) (err error) {
				now, err = c.q.read(ws, c.own, year, c.before).PageTx(ctx, tx, 51)
				return err
			}); err != nil {
				f.t.Fatal(err)
			}
			for _, e := range now {
				view(e, ws)
			}
			after = append(after, time.Since(started))
		}
		slices.Sort(before)
		slices.Sort(after)
		f.t.Logf("%-28s before %8.2f ms   after %8.2f ms   (%d events)", c.name, before[3].Seconds()*1000, after[3].Seconds()*1000, len(now))
		if c.own == nil && len(old) != len(now) {
			f.t.Errorf("%s: %d events, want %d", c.name, len(now), len(old))
		}
	}
	started := time.Now()
	n, csv := 0, NewEncoder("csv", io.Discard, false)
	for before := int64(0); ; {
		page := f.old(ws, year, before, Query{}, exportPageRows)
		n += len(page)
		for _, e := range page {
			if err := csv.Event(e); err != nil {
				f.t.Fatal(err)
			}
		}
		if len(page) < exportPageRows {
			break
		}
		before = page[len(page)-1].sequence
	}
	old := time.Since(started)
	started = time.Now()
	if err := f.service.Export(f.t.Context(), f.owner, workspace.Scope{ID: f.team, TeamID: f.team}, Query{}, "csv", io.Discard); err != nil {
		f.t.Fatal(err)
	}
	f.t.Logf("%-28s before %8.2f s    after %8.2f s    (%d events)", "export of a year", old.Seconds(), time.Since(started).Seconds(), n)
}
