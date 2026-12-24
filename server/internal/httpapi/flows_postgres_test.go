package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/flowlog"
)

// call is the fixture's raw request plus the session cookie rotation (the first response replaces the token).
func call(f *activityFixture, user, path string) (int, string, http.Header) {
	f.t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	r.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: f.tokens[user]})
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.DevSessionCookieName {
			f.tokens[user] = c.Value
		}
	}
	return w.Code, w.Body.String(), w.Header()
}

// GET /v1/flows and its export: the reader's status codes, the B5 page shape and the download.
func TestFlowsRoutesStatusesAndShape(t *testing.T) {
	f := newActivityFixture(t)
	route := func(edit func(*config.Config)) {
		cfg := config.Default()
		if edit != nil {
			edit(&cfg)
		}
		f.handler = NewRouter(Options{Config: cfg, Auth: auth.NewService(f.store, f.writer, nil, []string{"test-activity-key"}, false),
			Flows: flowlog.NewReader(f.store, cfg.Business), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	}
	route(func(c *config.Config) { c.Business.FlowRetentionFree = 7 * 24 * time.Hour })
	f.exec(`INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,consumer,target,path_mode,started_at,last_seen,outcome)
 VALUES('h:'||$1||':flowsroute',$2,$1,'activity-machine',$3,'ssh','root','relay',now()-interval '1 minute',now(),'allowed')`, f.machine, "personal:"+f.owner, f.owner)
	t.Cleanup(func() {
		_, _ = f.store.SQL().Exec(`DELETE FROM flow_events WHERE flow_key=$1`, "h:"+f.machine+":flowsroute")
	})
	code, body, _ := call(f, f.owner, "/v1/flows?workspace=personal&limit=10")
	var page struct{ Data map[string]json.RawMessage }
	if code != 200 || json.Unmarshal([]byte(body), &page) != nil {
		t.Fatalf("list = %d %s", code, body)
	}
	for _, key := range []string{"flows", "retention_days", "dropped"} {
		if page.Data[key] == nil {
			t.Fatalf("page lacks %q: %s", key, body)
		}
	}
	var rows []map[string]json.RawMessage
	if json.Unmarshal(page.Data["flows"], &rows) != nil || len(rows) != 1 {
		t.Fatalf("flows = %s", page.Data["flows"])
	}
	for _, key := range []string{"id", "started_at", "last_seen", "ended_at", "duration_ms", "open", "source", "destination", "protocol", "path", "bytes_up", "bytes_down", "outcome", "reason", "count", "access_session_id"} {
		if rows[0][key] == nil {
			t.Fatalf("row lacks %q: %s", key, body)
		}
	}
	for path, want := range map[string]int{
		"/v1/flows?workspace=personal&consumer=health_probe": 400,
		"/v1/flows?workspace=personal&limit=0":               400,
		"/v1/flows?workspace=personal&area=machine":          400,
		"/v1/flows?workspace=" + f.team:                      403,
		"/v1/flows/export?workspace=personal&format=csv":     400,
		"/v1/flows/export?workspace=personal&format=xml":     400,
	} {
		if code, body, _ := call(f, f.owner, path); code != want {
			t.Errorf("%s = %d %s, want %d", path, code, body, want)
		}
	}
	f.exec(`INSERT INTO teams(team_id,owner_account,generation,display_name) VALUES($1,$2,1,'Flow team')`, f.team, f.owner)
	f.exec(`INSERT INTO team_members(team_id,account_id,membership_generation,role,active) VALUES($1,$2,1,'admin',true),($1,$3,1,'member',true)`, f.team, f.owner, f.other)
	f.exec(`INSERT INTO flow_events(flow_key,workspace_id,dst_machine_id,dst_machine_name,src_account_id,consumer,target,path_mode,started_at,last_seen,outcome)
 VALUES('h:'||$1||':flowsroute',$2,$1,'activity-machine',$3,'ssh','root','relay',now()-interval '1 minute',now(),'allowed') ON CONFLICT (flow_key) DO UPDATE SET workspace_id=EXCLUDED.workspace_id`, f.machine, "team:"+f.team, f.owner)
	if code, body, _ := call(f, f.other, "/v1/flows?workspace="+f.team); code != 200 || !strings.Contains(body, `"flows":[]`) {
		t.Fatalf("a member read somebody else's team flows: %d %s", code, body)
	}
	code, body, header := call(f, f.owner, "/v1/flows/export?workspace="+f.team+"&format=csv")
	if code != 200 || !strings.HasPrefix(body, "id,started_at,") || !strings.Contains(header.Get("Content-Disposition"), "paperboat-flows-") {
		t.Fatalf("export = %d %q %v", code, body, header)
	}
	route(nil) // the shipped default: Free keeps no flow logs
	if code, body, _ := call(f, f.owner, "/v1/flows?workspace=personal"); code != 409 || !strings.Contains(body, `"plan_required"`) {
		t.Fatalf("flows off for Free = %d %s, want 409 plan_required", code, body)
	}
	if code, body, _ := call(f, f.owner, "/v1/flows/export?workspace=personal&format=csv"); code != 409 || !strings.Contains(body, `"plan_required"`) {
		t.Fatalf("personal export with flows off = %d %s, want 409 plan_required before the team-only 400", code, body)
	}
}
