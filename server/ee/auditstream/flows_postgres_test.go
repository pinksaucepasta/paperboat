package auditstream

import (
	"compress/gzip"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/activity"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// L11 B6: a destination streams final flow rows after the audit batch, only when include_flows is
// on, from the end of the flow log at the moment it was turned on, with its own cursor.
func TestPostgresAuditStreamFlows(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	x := fmt.Sprint(time.Now().UnixNano())
	owner, team := "asf_owner_"+x, "asf-"+x
	ws := "team:" + team
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO paperboat.users(id,workos_subject,primary_email,status,email_verified) VALUES($1,$1,$1||'@example.test','active',true)`, owner)
	exec(`INSERT INTO paperboat.teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Flow stream team')`, team, owner)
	exec(`INSERT INTO paperboat.team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true)`, team, owner)
	exec(`INSERT INTO paperboat.billing_workspaces(id,team_id,state,quantity,period_start,period_end) VALUES('team:'||$1,$1,'active',2,now()-interval '1 day',now()+interval '30 days')`, team)
	// flow inserts one row; final rows get the next final_sequence, finalized `age` ago.
	flow := func(key string, final bool, age string) {
		t.Helper()
		seq, at := "NULL", "NULL"
		if final {
			seq, at = "nextval('paperboat.flow_events_final_sequence')", "now()-interval '"+age+"'"
		}
		exec(`INSERT INTO paperboat.flow_events(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,consumer,target,path_mode,
 started_at,last_seen,ended_at,close_reason,bytes_up,bytes_down,outcome,final_sequence,finalized_at)
 VALUES($1,$2,'m_dst','db-1',$3,'ssh','22','relay',now()-interval '2 minutes',now()-interval '90 seconds',now()-interval '90 seconds','closed',10,20,'allowed',`+seq+`,`+at+`)`,
			"h:m_dst:"+key+x, ws, owner)
	}
	audited := func(action string) {
		t.Helper()
		if err := audit.NewWriter(store).Write(ctx, audit.Event{ActorUserID: owner, ActorType: audit.ActorUser, EventType: action, ResourceType: "team", ResourceID: team}); err != nil {
			t.Fatal(err)
		}
		exec(`ALTER TABLE paperboat.audit_events DISABLE TRIGGER audit_events_append_only`)
		exec(`UPDATE paperboat.audit_events SET created_at=now()-interval '1 minute' WHERE event_type=$1 AND resource_id=$2`, action, team)
		exec(`ALTER TABLE paperboat.audit_events ENABLE TRIGGER audit_events_append_only`)
	}

	type request struct {
		path   string
		header http.Header
		body   string
	}
	var mu sync.Mutex
	var got []request
	failFlows := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			zr, _ := gzip.NewReader(strings.NewReader(string(body)))
			body, _ = io.ReadAll(zr)
		}
		mu.Lock()
		defer mu.Unlock()
		if failFlows && strings.Contains(string(body), `"log":"flow"`) {
			w.WriteHeader(503)
			return
		}
		got = append(got, request{r.URL.Path, r.Header.Clone(), string(body)})
	}))
	defer srv.Close()
	s := New(store, activity.New(store, config.Default().Business), config.Default().Business, "test-encryption-key-0123456789abcdef", config.TransactionalMail{From: "a@example.test", ConsoleOrigin: "https://console.example.test"}, false)
	s.client = func() httpDoer { return srv.Client() }
	take := func() []request {
		t.Helper()
		exec(`UPDATE paperboat.audit_stream_destinations SET next_attempt_at=now() WHERE team_id=$1`, team)
		if err := s.Deliver(ctx); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		out := got
		got = nil
		return out
	}
	cursors := func() (auditCursor, flowCursor int64, attempts int) {
		t.Helper()
		if err := store.SQL().QueryRowContext(ctx, `SELECT cursor_sequence,flow_cursor,attempts FROM paperboat.audit_stream_destinations WHERE team_id=$1 AND kind='https'`, team).Scan(&auditCursor, &flowCursor, &attempts); err != nil {
			t.Fatal(err)
		}
		return
	}

	// Off: no flow lines, and every audit line names its log.
	d, err := s.Configure(ctx, owner, team, "https", Input{URL: "https://siem.example.test/hook"})
	if err != nil || d.IncludeFlows {
		t.Fatalf("configure = %+v err=%v", d, err)
	}
	secret := d.SigningSecret
	exec(`UPDATE paperboat.audit_stream_destinations SET url=$2 WHERE team_id=$1`, team, srv.URL)
	flow("before", true, "1 minute")
	audited("team.flows_exported")
	reqs := take()
	if len(reqs) != 1 || strings.Contains(reqs[0].body, `"log":"flow"`) || !strings.Contains(reqs[0].body, `"log":"audit","id":`) {
		t.Fatalf("flows off delivered %+v", reqs)
	}
	for _, line := range strings.Split(strings.TrimSpace(reqs[0].body), "\n") {
		if !strings.HasPrefix(line, `{"log":"audit",`) {
			t.Fatalf("audit line without its log: %s", line)
		}
	}

	// On: the cursor starts at the end of the flow log; the earlier final flow is not replayed.
	if d, err = s.Configure(ctx, owner, team, "https", Input{URL: "https://siem.example.test/hook", IncludeFlows: true}); err != nil || !d.IncludeFlows {
		t.Fatalf("include flows = %+v err=%v", d, err)
	}
	exec(`UPDATE paperboat.audit_stream_destinations SET url=$2 WHERE team_id=$1`, team, srv.URL)
	if list, err := s.List(ctx, owner, team); err != nil || len(list) != 1 || !list[0].IncludeFlows || list[0].FlowsPending != 0 {
		t.Fatalf("list after turning flows on = %+v err=%v", list, err)
	}
	auditBefore, _, _ := cursors()
	flow("open", false, "")
	flow("fresh", true, "1 second") // inside the settle window
	if reqs = take(); len(reqs) != 0 {
		t.Fatalf("open, unsettled or replayed flows delivered: %+v", reqs)
	}
	if list, _ := s.List(ctx, owner, team); len(list) != 1 || list[0].FlowsPending != 1 {
		t.Fatalf("flows pending = %+v", list)
	}
	exec(`UPDATE paperboat.flow_events SET finalized_at=now()-interval '1 minute' WHERE flow_key=$1`, "h:m_dst:fresh"+x)
	reqs = take()
	if len(reqs) != 1 {
		t.Fatalf("settled flow delivered in %d requests", len(reqs))
	}
	var line map[string]any
	if err = json.Unmarshal([]byte(strings.TrimSpace(reqs[0].body)), &line); err != nil {
		t.Fatalf("flow batch is not one JSON line: %q", reqs[0].body)
	}
	src, _ := line["source"].(map[string]any)
	dst, _ := line["destination"].(map[string]any)
	path, _ := line["path"].(map[string]any)
	if line["log"] != "flow" || line["workspace_id"] != ws || line["protocol"] != "ssh" || line["open"] != false || line["outcome"] != "allowed" ||
		line["duration_ms"] != float64(30000) || src["account_id"] != owner || dst["target"] != "22" || dst["machine_name"] != "db-1" || path["mode"] != "relay" {
		t.Fatalf("flow line = %s", reqs[0].body)
	}
	parts := strings.SplitN(strings.TrimPrefix(reqs[0].header.Get(SignatureHeader), "t="), ",v1=", 2)
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(parts[0] + "."))
	m.Write([]byte(reqs[0].body))
	if len(parts) != 2 || parts[1] != hex.EncodeToString(m.Sum(nil)) {
		t.Fatal("flow batch signature does not verify")
	}
	if auditNow, _, _ := cursors(); auditNow != auditBefore {
		t.Fatalf("flow delivery moved the audit cursor %d -> %d", auditBefore, auditNow)
	}

	// Editing the destination with include_flows still on keeps the flow cursor (no replay, no rewind).
	_, flowKept, _ := cursors()
	if _, err = s.Configure(ctx, owner, team, "https", Input{URL: "https://siem.example.test/hook", IncludeFlows: true}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.audit_stream_destinations SET url=$2 WHERE team_id=$1`, team, srv.URL)
	if _, flowEdited, _ := cursors(); flowKept == 0 || flowEdited != flowKept {
		t.Fatalf("editing with flows on moved the flow cursor %d -> %d", flowKept, flowEdited)
	}
	if reqs = take(); len(reqs) != 0 {
		t.Fatalf("editing replayed %+v", reqs)
	}

	// A failing flow send fails the tick and backs off; the audit cursor still moves on its success.
	mu.Lock()
	failFlows = true
	mu.Unlock()
	_, flowBefore, _ := cursors()
	audited("team.recording_commands_listed")
	flow("failing", true, "1 minute")
	reqs = take()
	auditAfter, flowAfter, attempts := cursors()
	if len(reqs) != 1 || !strings.Contains(reqs[0].body, "team.recording_commands_listed") || auditAfter == auditBefore || flowAfter != flowBefore || attempts != 1 {
		t.Fatalf("partial failure: reqs=%d audit %d->%d flow %d->%d attempts=%d", len(reqs), auditBefore, auditAfter, flowBefore, flowAfter, attempts)
	}
	if list, _ := s.List(ctx, owner, team); list[0].LastError == "" || list[0].FlowsPending != 1 {
		t.Fatalf("failing status = %+v", list)
	}
	mu.Lock()
	failFlows = false
	mu.Unlock()
	if reqs = take(); len(reqs) != 1 || !strings.Contains(reqs[0].body, `"log":"flow"`) {
		t.Fatalf("retry delivered %+v", reqs)
	}
	if _, flowNow, attempts := cursors(); flowNow == flowBefore || attempts != 0 {
		t.Fatalf("after retry flow cursor %d attempts %d", flowNow, attempts)
	}

	// The audit log cannot be read: flows still go out, and the tick counts as failed (backoff, alert).
	s.log = unreadableLog{s.log}
	_, flowBefore, _ = cursors()
	flow("audit-down", true, "1 minute")
	reqs = take()
	if _, flowNow, attempts := cursors(); len(reqs) != 1 || !strings.Contains(reqs[0].body, `"log":"flow"`) || flowNow == flowBefore || attempts != 1 {
		t.Fatalf("audit log down: reqs=%d flow %d->%d attempts=%d", len(reqs), flowBefore, flowNow, attempts)
	}
	s.log = s.log.(unreadableLog).activityLog
	if take(); func() int { _, _, a := cursors(); return a }() != 0 {
		t.Fatal("a readable log did not clear the failure")
	}

	// S3: flows go to their own objects under <workspace>/flows/. A row finalized just before flows were turned on
	// (unsettled then, maybe committed after the seed) is still sent once it settles.
	exec(`DELETE FROM paperboat.audit_stream_destinations WHERE team_id=$1`, team)
	flow("late", true, "1 second")
	if _, err = s.Configure(ctx, owner, team, "s3", Input{URL: "https://s3.example.test", Region: "eu-central-1", Bucket: "audit", Prefix: "pb", AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "secret", IncludeFlows: true}); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE paperboat.audit_stream_destinations SET url=$2 WHERE team_id=$1`, team, srv.URL)
	flow("s3", true, "1 minute")
	exec(`UPDATE paperboat.flow_events SET finalized_at=now()-interval '1 minute' WHERE flow_key=$1`, "h:m_dst:late"+x)
	reqs = take()
	prefix := "/audit/pb/team-" + team + "/flows/"
	if len(reqs) != 1 || !strings.HasPrefix(reqs[0].path, prefix) || !strings.HasSuffix(reqs[0].path, ".ndjson.gz") || strings.Count(reqs[0].body, `"log":"flow"`) != 2 {
		t.Fatalf("s3 flow upload = %+v", reqs)
	}
	// Streamed rows are the API's row shape: every field present, empty ones too.
	if !strings.Contains(reqs[0].body, `"reason":""`) || !strings.Contains(reqs[0].body, `"access_session_id":""`) {
		t.Fatalf("streamed row is not the API shape: %s", reqs[0].body)
	}
}

// unreadableLog is an audit log whose reads fail.
type unreadableLog struct{ activityLog }

func (unreadableLog) Since(context.Context, string, int64, int, time.Duration) ([]activity.Event, error) {
	return nil, errors.New("audit log down")
}
