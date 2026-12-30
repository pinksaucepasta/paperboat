package supportreport

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/clientreport"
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
	off, rate := false, 0.0
	s, err := New(store, Config{Enabled: true, DSN: dsn("1"), Release: "server-test", Environment: "test", LogsEnabled: &off, MetricsEnabled: &off, TracesSampleRate: &rate,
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
	s.CaptureNode(t.Context(), "node_b", node("paperboat-server")) // not a node's program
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
	if strings.Contains(got["1"], "node_") || strings.Contains(got["4"], "node_a") {
		t.Error("a node's report is in another project")
	}
	if hour := time.Now().UTC().Add(-time.Hour).Format("2006-01-02T15:"); !strings.Contains(got["5"], hour) && time.Now().Minute() != 0 {
		t.Error("a report that waited does not say when the failure was")
	}
	if len(store.records) != 2 {
		t.Errorf("%d records, want the server's and pb's", len(store.records))
	}
}
