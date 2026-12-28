package resourceusage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

func TestPostgresBandwidthHistory(t *testing.T) {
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
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	suffix := strings.ReplaceAll(now.Format("150405"), ".", "") + "_" + strings.ToLower(t.Name())
	a, b := "usage_a_"+suffix, "usage_b_"+suffix
	machine, session, client, node := "machine_"+suffix, "session_"+suffix, "client_"+suffix, "node_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{a, b} {
		exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user)
	}
	exec(`INSERT INTO user_machines(id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'linux','amd64','/workspace','online','occupied',true,1)`, machine, a, "env_"+suffix)
	exec(`INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'Usage','desktop','linux',ARRAY['account:read'],'active',$3,$3)`, client, a, now)
	exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,helper_terminal_session_id,expires_at,created_at,capabilities) VALUES('control_plane_signed',$1,$2,$3,$4,$5,'','token_usage',$6,$7,ARRAY['terminal','files'])`, session, machine, a, "env_"+suffix, client, now.Add(time.Hour), now.Add(-time.Minute))
	exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready) VALUES($1,'test','1.0','usage-epoch','ready',true)`, node)
	exec(`INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$2,decode(repeat('aa',32),'hex'),decode(repeat('bb',32),'hex'),decode('01','hex'),'Student relay','relay','account',$3,$1,true)`, "installation_"+suffix, node, a)
	defer func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM bandwidth_events WHERE workspace_hash IN (hashtextextended($1,0),hashtextextended($2,0))`, "personal:"+a, "personal:"+b)
		for _, query := range []string{`DELETE FROM native_usage_authorities WHERE machine_id=$1`, `DELETE FROM native_usage_reporting_status WHERE machine_id=$1 OR machine_id=$1||'_retired'`, `DELETE FROM user_machine_access_sessions WHERE user_machine_id=$1`, `DELETE FROM user_machines WHERE id=$1`} {
			_, _ = store.SQL().ExecContext(ctx, query, machine)
		}
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM selfhost_installations WHERE node_id=$1`, node)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM control_tunnel_nodes WHERE id=$1`, node)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM cli_client_sessions WHERE id=$1`, client)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id IN ($1,$2)`, a, b)
	}()

	var retiredStorageRemoved bool
	if e := store.SQL().QueryRowContext(ctx, `SELECT to_regclass('paperboat.codex_sessions') IS NULL
 AND NOT ('codex_host'=ANY(configured_capabilities))
 AND NOT ('codex_host'=ANY(observed_capabilities)) FROM user_machines WHERE id=$1`, machine).Scan(&retiredStorageRemoved); e != nil || !retiredStorageRemoved {
		t.Fatalf("retired integration storage/default capability remains: %v", e)
	}
	service := New(store)
	service.Now = func() time.Time { return now.Add(2 * time.Minute) }
	report := NativeReport{AccessSessionID: session, StreamID: "stream1", Consumer: "terminal", Mode: "direct", IntervalStart: now, IntervalEnd: now.Add(30 * time.Second), UploadBytes: 100, DownloadBytes: 200}
	for _, consumer := range []string{"retired_consumer", "retired_consumer_manage"} {
		retired := report
		retired.Consumer = consumer
		if _, e := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{retired}}); !errors.Is(e, ErrInvalid) {
			t.Fatalf("retired consumer was not rejected at reporting admission: %v", e)
		}
	}
	batch := NativeBatch{Reports: []NativeReport{report}}
	receipt, err := service.RecordNative(ctx, machine, 1, batch)
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("record: %+v %v", receipt, err)
	}
	// Retries and delayed lower counters cannot inflate or reduce totals.
	if _, err := service.RecordNative(ctx, machine, 1, batch); err != nil {
		t.Fatal(err)
	}
	report.UploadBytes = 50
	report.DownloadBytes = 80
	if _, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}}); err != nil {
		t.Fatal(err)
	}
	report.Mode = "relay"
	report.NodeID = node
	report.UploadBytes = 30
	report.DownloadBytes = 40
	if _, err := service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}}); err != nil {
		t.Fatal(err)
	}
	// Retired installations retain historical diagnostics, but cannot inflate
	// current machine coverage or make healthy current reporting incomplete.
	exec(`INSERT INTO native_usage_reporting_status(machine_id,installation_generation,workspace_id,last_seen,unrecorded_bytes,expired_bytes,rejected_reports,recording_incomplete) VALUES($1||'_retired',1,$2,$3,1,2,3,true)`, machine, "personal:"+a, now.Add(-time.Hour))
	scope := workspace.Scope{ID: "personal"}
	q := Query{Start: now, End: now.Add(time.Minute)}
	got, err := service.Get(ctx, a, scope, q)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Coverage.Native || strings.Contains(got.Coverage.Note, "Reporting 2 of 1") {
		t.Fatalf("retired reporter changed current coverage: %+v", got.Coverage)
	}
	if got.Totals.Bytes != (Bytes{Upload: 130, Download: 240}) || len(got.Resources) != 1 || len(got.Resources[0].Paths) != 2 || len(got.Series) != 1 {
		t.Fatalf("history=%+v", got)
	}
	exec(`UPDATE native_usage_reporting_status SET installation_generation=2 WHERE machine_id=$1`, machine)
	staleGeneration, e := service.Get(ctx, a, scope, q)
	if e != nil || !staleGeneration.Coverage.Native { // a machine that sent nothing yet is no gap
		t.Fatalf("a new machine counts as a gap: %+v %v", staleGeneration.Coverage, e)
	}
	exec(`UPDATE native_usage_reporting_status SET installation_generation=1,unrecorded_bytes=5 WHERE machine_id=$1`, machine)
	if lost, e := service.Get(ctx, a, scope, q); e != nil || lost.Coverage.Native || !strings.Contains(lost.Coverage.Note, "5 bytes were not recorded") {
		t.Fatalf("lost traffic is no gap: %+v %v", lost.Coverage, e)
	}
	exec(`UPDATE native_usage_reporting_status SET unrecorded_bytes=0 WHERE machine_id=$1`, machine)
	exec(`UPDATE native_usage_reporting_status SET installation_generation=1 WHERE machine_id=$1`, machine)
	q.Hosting = "self_hosted"
	got, err = service.Get(ctx, a, scope, q)
	if err != nil || got.Totals.Bytes != (Bytes{Upload: 30, Download: 40}) || got.Resources[0].Paths[0].NodeID != node {
		t.Fatalf("selfhost=%+v %v", got, err)
	}
	q.Hosting = ""
	got, err = service.Get(ctx, b, scope, q)
	if err != nil || got.Totals.Bytes != (Bytes{}) || len(got.Resources) != 0 {
		t.Fatalf("cross workspace=%+v %v", got, err)
	}
	q.Start = now.Add(time.Minute)
	q.End = now.Add(2 * time.Minute)
	got, err = service.Get(ctx, a, scope, q)
	if err != nil || got.Totals.Bytes != (Bytes{}) {
		t.Fatalf("time filter=%+v %v", got, err)
	}
	q.Start = now
	q.End = now.Add(time.Minute)
	q.Mode = "direct"
	got, err = service.Get(ctx, a, scope, q)
	if err != nil || got.Totals.Bytes != (Bytes{Upload: 100, Download: 200}) {
		t.Fatalf("direct=%+v %v", got, err)
	}
	// A wrong machine generation is rejected independently of valid reports.
	receipt, err = service.RecordNative(ctx, machine, 2, NativeBatch{Reports: []NativeReport{report}})
	if err != nil || len(receipt.RejectedIndices) != 1 {
		t.Fatalf("generation fencing=%+v %v", receipt, err)
	}
	// Revocation caps the stored reporting admission but does not erase earlier
	// authorized bytes. Deleting the access session does not erase that binding.
	exec(`UPDATE user_machine_access_sessions SET revoked_at=$2,state='revoked' WHERE id=$1`, session, now.Add(40*time.Second))
	report.StreamID = "revoked-late"
	report.IntervalEnd = now.Add(50 * time.Second)
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}})
	if err != nil || len(receipt.RejectedIndices) != 1 {
		t.Fatalf("revoked=%+v %v", receipt, err)
	}
	exec(`DELETE FROM user_machine_access_sessions WHERE id=$1`, session)
	report.StreamID = "retained-earlier"
	report.IntervalEnd = now.Add(20 * time.Second)
	report.UploadBytes = 5
	report.DownloadBytes = 7
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}})
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("retained=%+v %v", receipt, err)
	}
	edgeNode, edgeOperation := "edge_"+suffix, "edge_receipt_"+suffix
	exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready) VALUES($1,'test','1.0','usage-epoch','ready',true)`, edgeNode)
	defer func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM control_tunnel_nodes WHERE id=$1`, edgeNode)
	}()
	for range 2 {
		exec(`SELECT record_edge_bandwidth($1,$2,NULL,$3,'retained-route',1,'ingress',111,$4,$5,NULL)`, edgeOperation, "personal:"+a, edgeNode, now, now.Add(30*time.Second))
	}
	q.Mode = "edge"
	q.Hosting = "managed"
	got, err = service.Get(ctx, a, scope, q)
	if err != nil || got.Totals.Bytes != (Bytes{Upload: 111}) || len(got.Resources) != 1 || got.Resources[0].Paths[0].NodeID != edgeNode || got.Resources[0].Name != "" {
		t.Fatalf("accepted edge projection=%+v %v", got, err)
	}
	terminal, attachment := "terminal_"+suffix, "attachment_"+suffix
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account) VALUES($1,$2,'usage-terminal',$3)`, terminal, machine, a)
	defer func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM user_machine_terminal_sessions WHERE id=$1`, terminal)
	}()
	browserEnd := time.Now().UTC().Add(time.Second)
	browserStart := browserEnd.Truncate(time.Minute)
	if err := service.RecordBrowserAdmission(ctx, attachment, machine, terminal, edgeNode, a, browserEnd.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	browser := NativeReport{AccessSessionID: attachment, StreamID: attachment, Consumer: "terminal", Mode: "edge", IntervalStart: browserStart, IntervalEnd: browserEnd, UploadBytes: 17, DownloadBytes: 19}
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{browser}})
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("browser attachment=%+v %v", receipt, err)
	}
	browserQuery := Query{Start: browserStart, End: browserStart.Add(time.Minute), ResourceID: terminal, Mode: "edge"}
	got, err = service.Get(ctx, a, scope, browserQuery)
	if err != nil || got.Totals.Bytes != (Bytes{Upload: 17, Download: 19}) || got.Resources[0].Paths[0].NodeID != edgeNode {
		t.Fatalf("browser derived edge=%+v %v", got, err)
	}
	browser.NodeID = "different-node"
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{browser}})
	if err != nil || len(receipt.RejectedIndices) != 1 {
		t.Fatalf("browser edge fence=%+v %v", receipt, err)
	}
	for _, port := range []int{3000, 4000} {
		serviceSession := session + fmt.Sprint(port)
		exec(`INSERT INTO user_machine_access_sessions(credential_kind,id,user_machine_id,user_id,environment_id,cli_client_session_id,http_base_url,expires_at,created_at,capabilities,machine_service_port,machine_service_source_kind,machine_service_source_id,machine_service_source_generation,machine_service_team_fence) VALUES('control_plane_signed',$1,$2,$3,$4,$5,'',$6,$7,ARRAY['private_access'],$8,'automatic',$2,1,paperboat.machine_service_team_fence($3,$2,'automatic',$2,NULL))`, serviceSession, machine, a, "env_"+suffix, client, now.Add(time.Hour), now.Add(-time.Minute), port)
		serviceReport := NativeReport{AccessSessionID: serviceSession, StreamID: serviceSession, Consumer: "private_tcp", Mode: "direct", IntervalStart: now, IntervalEnd: now.Add(30 * time.Second), UploadBytes: int64(port)}
		receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{serviceReport}})
		if err != nil || receipt.Accepted != 1 {
			t.Fatalf("service port=%d: %+v %v", port, receipt, err)
		}
	}
	got, err = service.Get(ctx, a, scope, Query{Start: now, End: now.Add(time.Minute), ResourceID: machine, Mode: "direct"})
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]int64{}
	for _, resource := range got.Resources {
		if resource.Kind == "machine_service" {
			routes[resource.RouteID] = resource.Upload
			if resource.ID != machine {
				t.Fatalf("noncanonical service id %+v", resource)
			}
		}
	}
	if routes["tcp:3000"] != 3000 || routes["tcp:4000"] != 4000 || len(routes) != 2 {
		t.Fatalf("distinct services=%+v", got)
	}
	_, err = service.Get(ctx, a, workspace.Scope{ID: "not-a-member", TeamID: "not-a-member"}, q)
	if !errors.Is(err, workspace.ErrForbidden) {
		t.Fatalf("membership=%v", err)
	}
	// Retained admission permits delayed bytes after the access-session row
	// was deleted, but does not expose a foreign private node named by a host.
	exec(`UPDATE selfhost_installations SET scope_id=$2,name='Private outsider relay' WHERE node_id=$1`, node, b)
	report.Mode, report.NodeID, report.StreamID = "relay", node, "foreign-node"
	report.IntervalEnd, report.UploadBytes, report.DownloadBytes = now.Add(20*time.Second), 3, 4
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}})
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("foreign node observation=%+v %v", receipt, err)
	}
	got, err = service.Get(ctx, a, scope, Query{Start: now, End: now.Add(time.Minute), Mode: "relay", Hosting: "unknown"})
	if err != nil || got.Totals.Bytes != (Bytes{Upload: 3, Download: 4}) || len(got.Resources) != 1 || len(got.Resources[0].Paths) != 1 || got.Resources[0].Paths[0].NodeName != node {
		t.Fatalf("foreign node metadata disclosed or valid bytes lost: %+v %v", got, err)
	}
	// Retirement is not revocation of the owner's right to see earlier usage.
	exec(`UPDATE selfhost_installations SET scope_id=$2,state='removed',name='Student relay' WHERE node_id=$1`, node, a)
	report.StreamID, report.UploadBytes, report.DownloadBytes = "retired-owned-node", 6, 8
	receipt, err = service.RecordNative(ctx, machine, 1, NativeBatch{Reports: []NativeReport{report}})
	if err != nil || receipt.Accepted != 1 {
		t.Fatalf("retired owner observation=%+v %v", receipt, err)
	}
	got, err = service.Get(ctx, a, scope, Query{Start: now, End: now.Add(time.Minute), Mode: "relay", Hosting: "self_hosted"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, resource := range got.Resources {
		for _, path := range resource.Paths {
			if path.NodeID == node && path.NodeName == "Student relay" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("retired owned relay's historical identity lost")
	}
	t.Run("resource and path continuation", func(t *testing.T) {
		insert := `SELECT record_bandwidth($1,$2,'paging',$3,$3,'',$4,'Machine','relay','managed',$5,$5,1,2,$6,$7,NULL)`
		for i := 0; i < 201; i++ {
			id := fmt.Sprintf("page_%03d", i)
			exec(insert, "paging_"+suffix+id, "personal:"+a, id, machine, "node", now, now.Add(30*time.Second))
		}
		for i := 1; i < 33; i++ {
			exec(insert, fmt.Sprintf("paths_%s_%03d", suffix, i), "personal:"+a, "page_000", machine, fmt.Sprintf("node_%03d", i), now, now.Add(30*time.Second))
		}
		exec(insert, "foreign_paging_"+suffix, "personal:"+b, "page_999", machine, "node", now, now.Add(30*time.Second))
		// These paths are on the resource omitted by the first detail page.
		for i, path := range []struct {
			mode, hosting    string
			upload, download int64
		}{
			{"direct", "none", 7, 11}, {"edge", "self_hosted", 13, 17}, {"relay", "self_hosted", 19, 23},
		} {
			exec(`SELECT record_bandwidth($1,$2,'paging','page_200','page_200','',$3,'Machine',$4,$5,'','',$6,$7,$8,$9,NULL)`, fmt.Sprintf("aggregate_%s_%d", suffix, i), "personal:"+a, machine, path.mode, path.hosting, path.upload, path.download, now, now.Add(30*time.Second))
		}
		query := Query{Start: now, End: now.Add(time.Minute), ResourceKind: "paging", Limit: 200}
		first, err := service.Get(ctx, a, scope, query)
		if err != nil || len(first.Resources) != 200 || first.Pagination.Total != 201 || first.Pagination.NextOffset == nil || *first.Pagination.NextOffset != 200 || first.Totals.Bytes != (Bytes{Upload: 272, Download: 517}) {
			t.Fatalf("first page: %+v %v", first, err)
		}
		wantPaths := []PathTotal{
			{Mode: "direct", Hosting: "none", Bytes: Bytes{Upload: 7, Download: 11}},
			{Mode: "edge", Hosting: "self_hosted", Bytes: Bytes{Upload: 13, Download: 17}},
			{Mode: "relay", Hosting: "managed", Bytes: Bytes{Upload: 233, Download: 466}},
			{Mode: "relay", Hosting: "self_hosted", Bytes: Bytes{Upload: 19, Download: 23}},
		}
		var split Bytes
		for _, path := range first.Totals.ByPath {
			split.Upload += path.Upload
			split.Download += path.Download
		}
		if split != first.Totals.Bytes {
			t.Fatalf("paths add up to %+v, the total is %+v", split, first.Totals.Bytes)
		}
		if !slices.Equal(first.Totals.ByPath, wantPaths) || len(first.Series) != 1 || !slices.Equal(first.Series[0].ByPath, wantPaths) {
			t.Fatalf("whole-period path aggregates missing beyond detail page: totals=%+v series=%+v coverage=%+v", first.Totals, first.Series, first.Coverage)
		}
		dailyQuery := query
		dailyQuery.Start = now.Add(-72 * time.Hour)
		daily, e := service.Get(ctx, a, scope, dailyQuery)
		if e != nil || len(daily.Series) != 1 || !slices.Equal(daily.Series[0].ByPath, wantPaths) || !daily.Series[0].Start.Equal(now.Truncate(24*time.Hour)) {
			t.Fatalf("daily path aggregates: %+v %v", daily.Series, e)
		}
		query.Offset = 200
		last, err := service.Get(ctx, a, scope, query)
		if err != nil || len(last.Resources) != 1 || last.Resources[0].ID != "page_200" || last.Pagination.NextOffset != nil || last.Totals.Bytes != first.Totals.Bytes {
			t.Fatalf("last page: %+v %v", last, err)
		}
		empty := ""
		query.Offset = 0
		query.Limit = 1
		query.ResourceID = "page_000"
		query.RouteID = &empty
		query.MachineID = &machine
		paths, err := service.Get(ctx, a, scope, query)
		if err != nil || len(paths.Resources) != 1 || len(paths.Resources[0].Paths) != 32 || paths.Resources[0].PathPagination.Total != 33 || paths.Resources[0].PathPagination.NextOffset == nil || paths.Totals.Upload != 33 {
			t.Fatalf("path first: %+v %v", paths, err)
		}
		if !slices.Equal(paths.Totals.ByPath, []PathTotal{{Mode: "relay", Hosting: "managed", Bytes: Bytes{Upload: 33, Download: 66}}}) {
			t.Fatalf("path pagination truncated aggregate: %+v", paths.Totals)
		}
		query.PathOffset = 32
		tail, err := service.Get(ctx, a, scope, query)
		if err != nil || len(tail.Resources) != 1 || len(tail.Resources[0].Paths) != 1 || tail.Resources[0].PathPagination.NextOffset != nil || tail.Resources[0].Upload != 33 || tail.Totals.Bytes != paths.Totals.Bytes {
			t.Fatalf("path tail: %+v %v", tail, err)
		}
		if !slices.Equal(tail.Totals.ByPath, paths.Totals.ByPath) {
			t.Fatal("path offset changed aggregate")
		}
		query.PathOffset = 33
		exhausted, err := service.Get(ctx, a, scope, query)
		if err != nil || len(exhausted.Resources) != 1 || len(exhausted.Resources[0].Paths) != 0 || exhausted.Resources[0].PathPagination.Total != 33 {
			t.Fatalf("exhausted: %+v %v", exhausted, err)
		}
		query.MachineID = &empty
		none, err := service.Get(ctx, a, scope, query)
		if err != nil || none.Pagination.Total != 0 || len(none.Resources) != 0 || none.Totals.Bytes != (Bytes{}) {
			t.Fatalf("exact empty machine: %+v %v", none, err)
		}
	})

	assertTeamMemberHistory(t, store, service, suffix, a, b, now)
	assertNativeConsumerWorkspace(t, store, service, suffix, a, b, now)
	assertHostRulesUsage(t, store, service, suffix, a, b, now)
}

func TestUsageBounds(t *testing.T) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	for _, q := range []Query{{Start: now, End: now}, {Start: now.Add(-MaxWindow - time.Second), End: now}, {Start: now.Add(-time.Hour), End: now, Mode: "requested-relay"}, {Start: now.Add(-time.Hour), End: now, Hosting: "selfhost"}, {Start: now.Add(-time.Hour), End: now, Limit: 201}, {Start: now.Add(-time.Hour), End: now, PathLimit: 33}, {Start: now.Add(-time.Hour), End: now, Offset: -1}} {
		if q.Validate(now) == nil {
			t.Fatalf("accepted %+v", q)
		}
	}
	r := NativeReport{AccessSessionID: "session", StreamID: "stream", Consumer: "file_transfer", Mode: "relay", IntervalStart: now, IntervalEnd: now.Add(time.Second), UploadBytes: 1}
	if err := validateNativeReport(r, now.Add(time.Minute)); err != nil {
		t.Fatalf("relay unknown node: %v", err)
	}
	r.Mode = "unknown"
	if validateNativeReport(r, now.Add(time.Minute)) == nil {
		t.Fatal("accepted bytes without a path")
	}
	r.Mode = "relay"
	r.IntervalStart = r.IntervalStart.Add(time.Second)
	if validateNativeReport(r, now.Add(time.Minute)) == nil {
		t.Fatal("accepted unbounded interval key")
	}
}

func TestRecordEdgeBandwidthResolvesControlRoutesAndAuthoritiesOnPostgres(t *testing.T) {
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
	defer store.Close()
	ctx := context.Background()
	if err := db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	suffix := strings.ToLower(t.Name()) + "_" + now.Format("150405")
	user, env, machine, edgeNode := "user_"+suffix, "env_"+suffix, "machine_"+suffix, "edge_"+suffix
	terminal, termAuth, chanAuth := "term_"+suffix, "auth_term_"+suffix, "auth_chan_"+suffix
	controlRoute, tunnelID, tunnelRoute := "route_ctrl_"+suffix, "tun_"+suffix, "route_tun_"+suffix
	legacyRoute := "route_legacy_" + suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@usage.invalid','active')`, user)
	exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id,desired_state) VALUES($1,$2,$3,'active')`, env, "personal:"+user, user)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,online,installation_generation) VALUES($1,$2,$3,'hp','linux','amd64','/workspace','online','occupied',true,1)`, machine, user, env)
	exec(`INSERT INTO user_machine_terminal_sessions(id,user_machine_id,name,owner_account) VALUES($1,$2,'clean-desert-boat',$3)`, terminal, machine, user)
	exec(`INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,state,ready) VALUES($1,'test','1.0','usage-epoch','ready',true)`, edgeNode)
	exec(`INSERT INTO control_routes(id,environment_id,kind,public_host,target_host,target_port) VALUES($1,$2,'runtime_https_wss','hp.example.test','127.0.0.1',8080)`, controlRoute, env)
	exec(`INSERT INTO tunnels(id,account_id,name,desired_state,stable_endpoint_id,stable_endpoint,created_by_host_id,created_by_actor_id,deleted_at) VALUES($1,$2,'docs','deleted','endpoint_00000000-0000-4000-8000-000000000001','https://docs-'||md5($1)||'.example.test',$3,$2,now())`, tunnelID, user, machine)
	exec(`INSERT INTO tunnel_routes(id,tunnel_id,name,priority,protocol,match_type,match_hostname,origin_scheme,origin_address,tls_verification,generation,desired_state,created_by_actor_id,updated_by_actor_id,created_at,updated_at,deleted_at)
 VALUES($1,$2,'web',1,'http','managed','docs-'||md5($2)||'.example.test','http','127.0.0.1:3000','not_applicable',1,'deleted',$3,$3,now(),now(),now())`, tunnelRoute, tunnelID, user)
	defer func() {
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM bandwidth_events WHERE workspace_hash=hashtextextended($1,0)`, "personal:"+user)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM native_usage_authorities WHERE machine_id=$1`, machine)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM tunnels WHERE id=$1`, tunnelID)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM control_tunnel_nodes WHERE id=$1`, edgeNode)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM user_machine_terminal_sessions WHERE id=$1`, terminal)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM user_machines WHERE id=$1`, machine)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM control_environments WHERE id=$1`, env)
		_, _ = store.SQL().ExecContext(ctx, `DELETE FROM users WHERE id=$1`, user)
	}()

	svc := New(store)
	if err := svc.RecordBrowserAdmission(ctx, termAuth, machine, terminal, edgeNode, user, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordBrowserChannel(ctx, chanAuth, machine, edgeNode, user, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// 1. Browser terminal file upload over control_routes with terminal authority.
	exec(`SELECT record_edge_bandwidth($1,$2,$3,$4,$5,1,'ingress',10,$6,$7,$8)`, "op_term_"+suffix, "personal:"+user, user, edgeNode, controlRoute, now, now.Add(time.Second), termAuth)
	// 2. Counted browser channel (recording / Inbox download) with machine authority.
	exec(`SELECT record_edge_bandwidth($1,$2,$3,$4,$5,1,'ingress',20,$6,$7,$8)`, "op_chan_"+suffix, "personal:"+user, user, edgeNode, controlRoute, now, now.Add(time.Second), chanAuth)
	// 3. control_routes fallback when authority is absent.
	exec(`SELECT record_edge_bandwidth($1,$2,$3,$4,$5,1,'ingress',30,$6,$7,NULL)`, "op_ctrl_"+suffix, "personal:"+user, user, edgeNode, controlRoute, now, now.Add(time.Second))
	// 4. Soft-deleted tunnel route still resolves its tunnel and machine.
	exec(`SELECT record_edge_bandwidth($1,$2,$3,$4,$5,1,'egress',40,$6,$7,NULL)`, "op_tun_"+suffix, "personal:"+user, user, edgeNode, tunnelRoute, now, now.Add(time.Second))
	// 5. Truly unmatched route stores empty resource_name (never the route id).
	exec(`SELECT record_edge_bandwidth($1,$2,$3,$4,'route_missing',1,'egress',50,$5,$6,NULL)`, "op_miss_"+suffix, "personal:"+user, user, edgeNode, now, now.Add(time.Second))
	// 6. Legacy row already holding route_<uuid> as resource_name is blanked on read.
	exec(`SELECT record_bandwidth('edge:'||$1,$2,'route',$3,$3,'','','','edge','managed',$4,$4,0,60,$5,$6,$7)`, "op_legacy_"+suffix, "personal:"+user, legacyRoute, edgeNode, now, now.Add(time.Second), user)

	scope, err := workspace.Parse("personal:" + user)
	if err != nil {
		t.Fatal(err)
	}
	got, err := svc.Get(ctx, user, scope, Query{ActorAccountID: user, Start: now.Add(-time.Minute), End: now.Add(time.Minute), Limit: 20, PathLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Resource{}
	for _, r := range got.Resources {
		byID[r.Kind+"/"+r.ID] = r
	}
	for key, want := range map[string]struct {
		name, machineID, machineName string
		upload, download             int64
	}{
		"terminal/" + terminal: {"clean-desert-boat", machine, "hp", 10, 0},
		"machine/" + machine:   {"hp", machine, "hp", 50, 0},
		"tunnel/" + tunnelID:   {"docs", machine, "hp", 0, 40},
		"route/route_missing":  {"", "", "", 0, 50},
		"route/" + legacyRoute: {"", "", "", 0, 60},
	} {
		r, ok := byID[key]
		if !ok || r.Name != want.name || r.MachineID != want.machineID || r.MachineName != want.machineName || r.Upload != want.upload || r.Download != want.download {
			t.Errorf("%s: got %+v (found=%v), want %+v", key, r, ok, want)
		}
	}
}
