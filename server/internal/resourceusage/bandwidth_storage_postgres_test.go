package resourceusage

import (
	"fmt"
	"math/rand"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// The same random reports (cumulative growth, replays, older copies, late minutes, ends that cross an hour, members that
// become known, renames) go through the storage before 746 and the new one, packed at random moments: every report is charged the same growth, and the
// usage page answers what the old rows sum to for whole and partial hours. Remove with the old tables.
func TestBandwidthByPathChargesAndReadsLikeTheOldRowsPostgres(t *testing.T) {
	store, ctx, user, workspaceID := openHourlyStore(t)
	t.Cleanup(func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_events WHERE workspace_id=$1`, workspaceID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM resource_bandwidth_hourly WHERE workspace_id=$1`, workspaceID)
	})
	const oldUpsert = `INSERT INTO resource_bandwidth_events(operation_id,workspace_id,resource_kind,resource_id,resource_name,resource_route_id,machine_id,machine_name,mode,hosting,node_id,node_name,upload_bytes,download_bytes,interval_start,interval_end,actor_account_id)
VALUES($1,$2,'exec',$3,$4,'',$5,$4,$6,'managed','n','node',$7,$8,$9,$10,$11)
ON CONFLICT(operation_id) DO UPDATE SET actor_account_id=coalesce(resource_bandwidth_events.actor_account_id,EXCLUDED.actor_account_id),upload_bytes=greatest(resource_bandwidth_events.upload_bytes,EXCLUDED.upload_bytes),download_bytes=greatest(resource_bandwidth_events.download_bytes,EXCLUDED.download_bytes),interval_end=greatest(resource_bandwidth_events.interval_end,EXCLUDED.interval_end)`
	const newWrite = `SELECT record_bandwidth($1,$2,'exec',$3,$4,'',$5,$4,$6,'managed','n','node',$7,$8,$9,$10,$11)`
	seed := time.Now().UnixNano()
	random := rand.New(rand.NewSource(seed))
	now := time.Now().UTC().Truncate(time.Second)
	type stream struct {
		op, resource, mode string
		start, end         time.Time
		up, down           int64
		actor              any
	}
	streams := make([]stream, 120)
	for i := range streams {
		start := now.Add(-time.Duration(random.Intn(75*60)+600) * time.Minute).Truncate(time.Minute)
		streams[i] = stream{op: fmt.Sprintf("proof:%s:%d", workspaceID, i), resource: fmt.Sprintf("r%d", random.Intn(6)), mode: []string{"relay", "edge"}[random.Intn(2)], start: start, end: start.Add(time.Second)}
	}
	grown := func(query, op string, up, down int64) int64 {
		t.Helper()
		var previousUp, previousDown int64
		if err := store.SQL().QueryRowContext(ctx, query, op).Scan(&previousUp, &previousDown); err != nil {
			t.Fatal(err)
		}
		return max(previousUp, up) + max(previousDown, down) - previousUp - previousDown
	}
	var charged int64
	for n := 0; n < 1500; n++ {
		s := &streams[random.Intn(len(streams))]
		send := *s
		switch random.Intn(4) {
		case 0: // the last report again
		case 1: // an older, smaller copy
			send.up, send.down = s.up/2, s.down/3
		default:
			s.up, s.down = s.up+int64(random.Intn(5000)), s.down+int64(random.Intn(5000))
			s.end = s.end.Add(time.Duration(random.Intn(20)) * time.Minute)
			if random.Intn(5) == 0 {
				s.actor = user
			}
			send = *s
		}
		// As RecordNative and the retention worker do, at any moment.
		if random.Intn(10) == 0 {
			if _, err := store.SQL().ExecContext(ctx, `SELECT * FROM pack_bandwidth($1,$2)`, random.Intn(20)+1, now.Add(-time.Duration(random.Intn(70))*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.SQL().ExecContext(ctx, `SELECT unpack_bandwidth($1,(SELECT array_agg(minute) FROM generate_series($2::timestamptz,$3::timestamptz+interval '1 hour',interval '1 hour') minute))`, "m"+send.resource, send.start, s.end); err != nil {
			t.Fatal(err)
		}
		oldGrowth := grown(`SELECT coalesce(max(upload_bytes),0),coalesce(max(download_bytes),0) FROM resource_bandwidth_events WHERE operation_id=$1`, send.op, send.up, send.down)
		newGrowth := grown(`SELECT coalesce(max(upload_bytes),0),coalesce(max(download_bytes),0) FROM bandwidth_events WHERE operation=bandwidth_key($1)`, send.op, send.up, send.down)
		if oldGrowth != newGrowth {
			t.Fatalf("seed %d, report %d: charged %d, before %d", seed, n, newGrowth, oldGrowth)
		}
		charged += newGrowth
		name := []string{"laptop", "renamed"}[random.Intn(2)]
		for _, query := range []string{oldUpsert, newWrite} {
			if _, err := store.SQL().ExecContext(ctx, query, send.op, workspaceID, send.resource, name, "m"+send.resource, send.mode, send.up, send.down, send.start, send.end, send.actor); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := store.SQL().ExecContext(ctx, `SELECT * FROM pack_bandwidth(500,$1)`, now.Add(-30*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var single, packed int
	if err := store.SQL().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM bandwidth_events WHERE workspace_hash=hashtextextended($1,0)),(SELECT count(*) FROM bandwidth_packed WHERE workspace_hash=hashtextextended($1,0))`, workspaceID).Scan(&single, &packed); err != nil || single == 0 || packed == 0 {
		t.Fatalf("seed %d: %d single and %d packed rows, want both kinds: %v", seed, single, packed, err)
	}
	assertBucketsMatchRaw(t, store, ctx, workspaceID)
	service := New(store)
	for n := 0; n < 40; n++ {
		start := now.Add(-time.Duration(random.Intn(80*60*60)+60) * time.Second)
		end := start.Add(time.Duration(random.Intn(int(now.Sub(start)/time.Second))+1) * time.Second)
		if n == 0 {
			start, end = now.Add(-89*time.Hour), now
		}
		actor := []string{"", user}[n%2]
		got, err := service.Get(ctx, user, workspace.Scope{ID: "personal"}, Query{Start: start, End: end, Limit: MaxResources, ActorAccountID: actor})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := store.SQL().QueryContext(ctx, `SELECT resource_id,mode,sum(upload_bytes)::bigint,sum(download_bytes)::bigint FROM resource_bandwidth_events
 WHERE workspace_id=$1 AND interval_end>=$2 AND interval_end<$3 AND ($4='' OR actor_account_id=$4) GROUP BY 1,2`, workspaceID, start, end, actor)
		if err != nil {
			t.Fatal(err)
		}
		want, total := map[string]Bytes{}, Bytes{}
		for rows.Next() {
			var resource, mode string
			var b Bytes
			if err := rows.Scan(&resource, &mode, &b.Upload, &b.Download); err != nil {
				t.Fatal(err)
			}
			want[resource+"/"+mode] = b
			total.Upload, total.Download = total.Upload+b.Upload, total.Download+b.Download
		}
		rows.Close()
		if got.Totals.Bytes != total || n == 0 && total.Upload+total.Download != charged {
			t.Fatalf("seed %d, window %d (%s to %s, member %q): %+v, old rows %+v, charged %d", seed, n, start, end, actor, got.Totals.Bytes, total, charged)
		}
		for _, r := range got.Resources {
			for _, p := range r.Paths {
				if want[r.ID+"/"+p.Mode] != p.Bytes {
					t.Fatalf("seed %d, window %d: %s over %s = %+v, old rows %+v", seed, n, r.ID, p.Mode, p.Bytes, want[r.ID+"/"+p.Mode])
				}
				delete(want, r.ID+"/"+p.Mode)
			}
		}
		if len(want) != 0 {
			t.Fatalf("seed %d, window %d: missing %v", seed, n, want)
		}
	}
}

// During the rollout the replaced server may take a packed report again, which the forward trigger stores as a row: the next
// unpack of that hour keeps the row instead of failing on it (and with it every later batch of the machine).
func TestUnpackKeepsAReportThatIsARowAlreadyPostgres(t *testing.T) {
	store, ctx, _, workspaceID := openHourlyStore(t)
	end := time.Now().UTC().Add(-5 * time.Hour).Truncate(time.Hour).Add(30 * time.Minute)
	machine, operation := "m"+workspaceID, "native:"+workspaceID
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	record := func(bytes int64) {
		t.Helper()
		exec(`SELECT record_bandwidth($1,$2,'exec','r','r','',$3,'m','relay','managed','n','node',$4,0,$5,$5,NULL)`, operation, workspaceID, machine, bytes, end)
	}
	record(5)
	exec(`SELECT * FROM pack_bandwidth(500,now())`)
	record(9)
	exec(`SELECT unpack_bandwidth($1,ARRAY[$2::timestamptz])`, machine, end)
	var rows, packed, bytes int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*),(SELECT count(*) FROM bandwidth_packed WHERE workspace_hash=hashtextextended($1,0)),max(upload_bytes) FROM bandwidth_events WHERE workspace_hash=hashtextextended($1,0)`, workspaceID).Scan(&rows, &packed, &bytes); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || packed != 0 || bytes != 9 {
		t.Fatalf("%d rows, %d packed, %d bytes; want the one later report of 9 bytes", rows, packed, bytes)
	}
}
