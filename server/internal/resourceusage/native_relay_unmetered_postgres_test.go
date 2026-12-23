package resourceusage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// Native relay bytes on a hosted node are recorded once, as the greatest cumulative counters of each per-minute record, and each
// growth is charged once to the workspace's pool (the same allowance as edge traffic); direct bytes are recorded and never charged.
func TestNativeRelayBytesAreRecordedAndChargedOncePostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() }) // the first cleanup runs last: later cleanups still use store
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	x := fmt.Sprint(time.Now().UnixNano())
	user, machine, session, client, node := "relay_debit_u_"+x, "relay_debit_m_"+x, "relay_debit_s_"+x, "relay_debit_c_"+x, "relay_debit_n_"+x
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, q := range []string{
			`DELETE FROM bandwidth_events WHERE machine_hash=hashtextextended($1,0)`,
			`DELETE FROM native_usage_reporting_status WHERE machine_id=$1`,
			`DELETE FROM native_usage_authorities WHERE machine_id=$1`,
			`DELETE FROM user_machine_access_sessions WHERE user_machine_id=$1`,
			`DELETE FROM user_machines WHERE id=$1`,
		} {
			_, _ = store.SQL().ExecContext(context.Background(), q, machine)
		}
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM cli_client_sessions WHERE id=$1`, client)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM control_tunnel_nodes WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, user)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM billing_workspaces WHERE id='personal:'||$1`, user)
		_, _ = store.SQL().ExecContext(context.Background(), `DELETE FROM users WHERE id=$1`, user)
	})
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1)`, machine, user)
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'Usage','desktop','linux',ARRAY['account:read'],'active',$3,$3)`, client, user, now)
	exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,created_at,capabilities) VALUES('control_plane_signed',$1,$2,$3,$2,$4,'','fixture',$5,$6,ARRAY['files'])`, session, machine, user, client, now.Add(time.Hour), now.Add(-time.Minute))
	exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch) VALUES($1,'default','1.0',$1)`, node)

	service := New(store)
	service.Debiter = billing.NewWorkspaceService(store, nil, "")
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO billing_operator_policy(singleton,personal_allowance_bytes,team_allowance_bytes) VALUES(true,NULL,NULL) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	report := func(stream, mode, nodeID string, up, down int64) NativeReport {
		return NativeReport{AccessSessionID: session, StreamID: stream, Consumer: "file_transfer", Mode: mode, NodeID: nodeID, IntervalStart: now, IntervalEnd: now.Add(20 * time.Second), UploadBytes: up, DownloadBytes: down}
	}
	send := func(r NativeReport) {
		t.Helper()
		// Whatever was reported before is packed: a replay or a grown report must still find it.
		exec(`SELECT * FROM pack_bandwidth(500,$1)`, now.Add(2*time.Hour))
		receipt, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{r}})
		if err != nil || receipt.Accepted != 1 {
			t.Fatalf("report %+v: %+v %v", r, receipt, err)
		}
	}
	want := func(up, down int64, why string) {
		t.Helper()
		var gotUp, gotDown int64
		if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(upload_bytes),0),coalesce(sum(download_bytes),0) FROM bandwidth_reports JOIN bandwidth_paths ON id=path_id WHERE machine_id=$1`, machine).Scan(&gotUp, &gotDown); err != nil {
			t.Fatal(err)
		}
		if gotUp != up || gotDown != down {
			t.Fatalf("%s: recorded %d up %d down, want %d/%d", why, gotUp, gotDown, up, down)
		}
	}

	send(report("hosted", "relay", node, 100, 50))
	want(100, 50, "first hosted relay report")
	send(report("hosted", "relay", node, 100, 50))
	want(100, 50, "a replayed report records nothing more")
	send(report("hosted", "relay", node, 80, 20))
	want(100, 50, "a lower out-of-order report keeps the greater counters")
	send(report("hosted", "relay", node, 300, 50))
	want(300, 50, "the cumulative record grows")
	send(report("direct", "direct", "", 1000, 1000))
	want(1300, 1050, "direct bytes are recorded")
	// The same report posted by several connections at once is recorded once: the batches of one machine run one at a time.
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report("burst", "relay", node, 200, 100)}})
			if err != nil || receipt.Accepted != 1 {
				t.Errorf("concurrent replay: %+v %v", receipt, err)
			}
		}()
	}
	wg.Wait()
	want(1500, 1150, "a report replayed concurrently is recorded once")
	// One batch: a stream that grows and is replayed within it, and between them a report nothing permits.
	unknown := report("batch", "relay", node, 5000, 5000)
	unknown.AccessSessionID = "relay_debit_nobody_" + x
	receipt, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report("batch", "relay", node, 10, 10), unknown, report("batch", "relay", node, 30, 10), report("batch", "relay", node, 10, 10)}})
	if err != nil || receipt.Accepted != 3 || !slices.Equal(receipt.RejectedIndices, []int{1}) {
		t.Fatalf("mixed batch: %+v %v", receipt, err)
	}
	want(1530, 1160, "a batch records the growth within it once and refuses only the report nothing permits")
	// Hosted relay growth: 300+50 on the first stream, 200+100 on the burst stream, 30+10 in the batch; the replays and the lower
	// reports add nothing.
	var observed int64
	if err := store.SQL().QueryRowContext(ctx, `SELECT coalesce(sum(observed_bytes),0) FROM billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, user).Scan(&observed); err != nil || observed != 690 {
		t.Fatalf("workspace observed %d bytes (err %v), want 690: relay growth only, once, no direct bytes", observed, err)
	}

	// A batch of two hours takes the older hour's row of the shared traffic total first, whatever order it is sent in, or two
	// machines' batches could wait for each other. Here the newer hour's row is held: the batch must wait there with the older one.
	exec(`UPDATE native_usage_authorities SET admitted_at=$2 WHERE machine_id=$1`, machine, now.Add(-3*time.Hour))
	hours := func(up int64) NativeBatch {
		newer, older := report("hours", "direct", "", up, 0), report("hours", "direct", "", up, 0)
		older.IntervalStart, older.IntervalEnd = older.IntervalStart.Add(-time.Hour), older.IntervalEnd.Add(-time.Hour)
		unknown := newer
		unknown.AccessSessionID = "relay_debit_nobody_" + x
		return NativeBatch{Reports: []NativeReport{newer, unknown, older}}
	}
	if receipt, err := service.RecordNative(ctx, machine, 1, hours(1)); err != nil || receipt.Accepted != 2 || !slices.Equal(receipt.RejectedIndices, []int{1}) {
		t.Fatalf("batch of two hours: %+v %v", receipt, err)
	}
	const hourRow = `SELECT 1 FROM traffic_hourly WHERE category='direct' AND shard=abs(hashtextextended($1,0)%16) AND hour=date_trunc('hour',$2::timestamptz AT TIME ZONE 'UTC') AT TIME ZONE 'UTC' FOR UPDATE`
	hold, err := store.SQL().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback()
	var one, holder int
	if err := hold.QueryRowContext(ctx, hourRow, machine, now).Scan(&one); err != nil {
		t.Fatal(err)
	}
	if err := hold.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() {
		_, err := service.RecordNative(ctx, machine, 1, hours(2))
		sent <- err
	}()
	for waiting, deadline := false, time.Now().Add(8*time.Second); !waiting; time.Sleep(20 * time.Millisecond) {
		if err := store.SQL().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))`, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the batch did not wait for the held hour")
		}
	}
	if err := store.SQL().QueryRowContext(ctx, hourRow+` SKIP LOCKED`, machine, now.Add(-time.Hour)).Scan(&one); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("the batch waits for the newer hour without holding the older one (%v): two machines could deadlock", err)
	}
	if err := hold.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}

	// Debits lock their workspace's billing rows until the commit, so they are made by workspace and then oldest first, whatever
	// order the batch is in: machines that carry the same two workspaces cannot wait for each other.
	first, firstSession := "relay_debit_a_"+x, "relay_debit_t_"+x
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, first)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM billing_workspace_usage_periods WHERE workspace_id='personal:'||$1`, `DELETE FROM billing_workspaces WHERE id='personal:'||$1`, `DELETE FROM users WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(context.Background(), q, first)
		}
	})
	exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,created_at,capabilities) VALUES('control_plane_signed',$1,$2,$3,$2,$4,'','fixture',$5,$6,ARRAY['files'])`, firstSession, machine, user, client, now.Add(time.Hour), now.Add(-time.Minute))
	exec(`UPDATE native_usage_authorities SET admitted_at=$2 WHERE machine_id=$1`, machine, now.Add(-3*time.Hour))
	exec(`UPDATE native_usage_authorities SET workspace_id='personal:'||$2 WHERE access_session_id=$1`, firstSession, first)
	debits := &orderedDebiter{next: service.Debiter}
	service.Debiter = debits
	last, newer, older := report("order", "relay", node, 1, 0), report("order", "relay", node, 2, 0), report("order", "relay", node, 3, 0)
	newer.AccessSessionID, older.AccessSessionID = firstSession, firstSession
	older.IntervalStart, older.IntervalEnd = older.IntervalStart.Add(-time.Hour), older.IntervalEnd.Add(-time.Hour)
	last.IntervalStart, last.IntervalEnd = older.IntervalStart, older.IntervalEnd // the oldest, of the workspace that comes last
	if receipt, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{last, newer, older}}); err != nil || receipt.Accepted != 3 {
		t.Fatalf("batch of two workspaces: %+v %v", receipt, err)
	}
	if want := []string{"personal:" + first + " 3", "personal:" + first + " 2", "personal:" + user + " 1"}; !slices.Equal(debits.made, want) {
		t.Fatalf("debits were made in the order %v, want %v", debits.made, want)
	}
	// Two machines report the same two workspaces in opposite order, and each keeps its first debit open until the other has one
	// too: only with one order for all can the second not get that far. A deadlock is replayed, so it shows as extra debits.
	machine2, session2, firstSession2 := "relay_debit_m2_"+x, "relay_debit_s2_"+x, "relay_debit_t2_"+x
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM bandwidth_events WHERE machine_hash=hashtextextended($1,0)`, `DELETE FROM native_usage_reporting_status WHERE machine_id=$1`, `DELETE FROM native_usage_authorities WHERE machine_id=$1`,
			`DELETE FROM user_machine_access_sessions WHERE user_machine_id=$1`, `DELETE FROM user_machines WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(context.Background(), q, machine2)
		}
	})
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$1,'linux','amd64','/workspace','online','occupied',true,1)`, machine2, user)
	for _, id := range []string{session2, firstSession2} {
		exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,created_at,capabilities) VALUES('control_plane_signed',$1,$2,$3,$2,$4,'','fixture',$5,$6,ARRAY['files'])`, id, machine2, user, client, now.Add(time.Hour), now.Add(-time.Minute))
	}
	exec(`UPDATE native_usage_authorities SET workspace_id='personal:'||$2 WHERE access_session_id=$1`, firstSession2, first)
	debits.made, debits.both = nil, make(chan struct{})
	for m, sessions := range map[string][]string{machine: {session, firstSession}, machine2: {firstSession2, session2}} {
		wg.Go(func() {
			a, b := report("opposite", "relay", node, 1, 0), report("opposite", "relay", node, 1, 0)
			a.AccessSessionID, b.AccessSessionID = sessions[0], sessions[1]
			if receipt, err := service.RecordNative(ctx, m, 1, NativeBatch{Reports: []NativeReport{a, b}}); err != nil || receipt.Accepted != 2 {
				t.Errorf("%s: %+v %v", m, receipt, err)
			}
		})
	}
	wg.Wait()
	if len(debits.made) != 4 {
		t.Fatalf("two machines with the same two workspaces made %d debits, want 4: they waited for each other and one was replayed (%v)", len(debits.made), debits.made)
	}
}

// orderedDebiter notes the debits; with both set, a transaction's debit waits until a second one is made, for at most 2 s.
type orderedDebiter struct {
	next BandwidthDebiter
	mu   sync.Mutex
	made []string
	both chan struct{}
}

func (d *orderedDebiter) DebitWorkspaceBandwidthTx(ctx context.Context, tx *db.Tx, workspace string, bytes int64, at time.Time) (int64, bool, error) {
	granted, exhausted, err := d.next.DebitWorkspaceBandwidthTx(ctx, tx, workspace, bytes, at)
	d.mu.Lock()
	d.made = append(d.made, fmt.Sprint(workspace, " ", bytes))
	count := len(d.made)
	d.mu.Unlock()
	if d.both != nil && count == 2 {
		close(d.both)
	}
	if d.both != nil && count == 1 {
		select {
		case <-d.both:
		case <-time.After(2 * time.Second):
		}
	}
	return granted, exhausted, err
}
