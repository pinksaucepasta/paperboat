package supportreport

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// Each program's failures arrive in its own project, a node's with the node the server knows it as and without a record of
// ours, and a stream of them does not use up what the server's own failures may send.
func TestReportsReachTheirOwnProjects(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{} // by project
	tracker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body io.Reader = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			body, _ = gzip.NewReader(r.Body)
		}
		data, _ := io.ReadAll(body)
		mu.Lock()
		got[strings.Split(r.URL.Path, "/")[2]] += string(data)
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer tracker.Close()
	dsn := func(project string) string {
		return strings.Replace(tracker.URL, "://", "://public@", 1) + "/" + project
	}
	store := &memoryStore{}
	on, off, rate := true, false, 0.0
	s, err := New(store, Config{Enabled: true, DSN: dsn("1"), Release: "server-test", Environment: "test", LogsEnabled: &on, MetricsEnabled: &off, TracesSampleRate: &rate,
		Projects: map[string]string{"pb": dsn("6"), "relay": dsn("5"), "edge": dsn("4")}})
	if err != nil {
		t.Fatal(err)
	}
	node := func(component string) clientreport.NodeReport {
		r := clientReportFor("service_lifecycle")
		r.Component, r.Stage, r.Code = component, "serve", "service_failed"
		return clientreport.NodeReport{Report: r, AgeSeconds: 3600}
	}
	for range 15 { // more than the server's own allowance for one kind of failure
		s.CaptureNode(t.Context(), "node_a", node(clientreport.Relay))
	}
	s.CaptureNode(t.Context(), "node_b", node(clientreport.Edge))
	s.CaptureNode(t.Context(), "node_b", node("paperboat-server"))                                                                          // not a node's program
	s.CaptureNodeLines("node_c", clientreport.Relay, true, slices.Repeat([]reporting.Line{{Level: "info", Message: "relay started"}}, 100)) // other people's: they take nothing of the owner's
	s.CaptureNodeLines("node_a", clientreport.Relay, false, []reporting.Line{
		{Level: "warn", Message: "connection refused zoe@example.test", Fields: map[string]string{"status": "503", "error": "timeout", "machine_id": "machine_secret", "component": "paperboat-server"}},
		{Level: "nonsense", Message: "never_sent"}})
	if s.AdmitLine() {
		s.CaptureLine(reporting.Line{Level: "info", Message: "server started"})
	}
	s.CaptureClient(t.Context(), "user_a", clientReportFor("connect"))
	s.CaptureFailure(t.Context(), "paperboat-server", "service_lifecycle", "service_error", "service_failed", io.ErrUnexpectedEOF)
	s.Flush(t.Context())
	mu.Lock()
	defer mu.Unlock()
	for project, want := range map[string]string{"1": `"component":"paperboat-server"`, "4": `"node":"node_b"`, "5": `"node":"node_a"`, "6": `"component":"paperboat-cli"`} {
		if !strings.Contains(got[project], want) {
			t.Errorf("project %s has no %s: %.300s", project, want, got[project])
		}
	}
	for project, want := range map[string]string{"1": "server started", "5": "connection refused"} {
		if !strings.Contains(got[project], `"type":"log"`) || !strings.Contains(got[project], want) {
			t.Errorf("project %s has no log line %q", project, want)
		}
	}
	for _, private := range []string{"zoe", "machine_secret", "never_sent", "timeout"} {
		if strings.Contains(got["5"], private) {
			t.Errorf("a node's line holds %q", private)
		}
	}
	for project, others := range map[string][]string{"1": {"node_a", "node_b", "node_c"}, "4": {"node_a", "node_c"}, "5": {"node_b"}, "6": {"node_a", "node_b", "node_c"}} {
		for _, node := range others { // whole IDs: the server's own failure names this file, node_report_test.go
			if strings.Contains(got[project], `"`+node+`"`) {
				t.Errorf("project %s holds something of %s: %s", project, node, got[project])
			}
		}
	}
	if n := strings.Count(got["5"], "relay started"); n != 30 {
		t.Errorf("%d lines of other people's nodes, want 30", n)
	}
	if hour := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:"); !strings.Contains(got["5"], hour) && time.Now().Minute() != 0 {
		t.Error("a report that waited does not say when the failure was")
	}
	if len(store.records) != 2 {
		t.Errorf("%d records, want the server's and pb's", len(store.records))
	}
}
