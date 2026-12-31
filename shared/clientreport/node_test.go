package clientreport

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// intake is a server that takes nodes' reports while up is set.
type intake struct {
	mu   sync.Mutex
	up   bool
	got  []NodeReport
	raw  string
	auth string
}

func (i *intake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if !i.up || r.URL.Path != NodePath {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(r.Body)
	var report NodeReport
	if json.Unmarshal(body, &report) != nil || !report.ValidNode() {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	i.got, i.raw, i.auth = append(i.got, report), i.raw+string(body), r.Header.Get("Authorization")
	w.WriteHeader(http.StatusNoContent)
}

func (i *intake) set(up bool) {
	i.mu.Lock()
	i.up = up
	i.mu.Unlock()
}

func nodeReporter(t *testing.T) *reporting.Reporter {
	t.Helper()
	t.Setenv("PAPERBOAT_SENTRY_ENABLED", "true")
	t.Setenv("PAPERBOAT_SENTRY_RELEASE", "2026.12.31.0")
	t.Setenv("PAPERBOAT_SENTRY_DSN", "")
	reporter, err := reporting.NewNode(Relay, NewNodeSender())
	if err != nil || !reporter.Enabled() {
		t.Fatalf("a node without a DSN does not report: %v", err)
	}
	reporter.DiscardLocalFaults()
	return reporter
}

type privateError struct{}

func (privateError) Error() string { return "dial visitor.example.test 203.0.113.9 token=secret" }

// What a relay reports while its server is away is kept, also across a restart, and arrives when the server is back: in
// fixed words, with the age of the failure and nothing of the error's text.
func TestANodesReportsWaitForItsServer(t *testing.T) {
	server := &intake{}
	listener := httptest.NewServer(server)
	defer listener.Close()
	path := filepath.Join(t.TempDir(), reporting.ServerQueueFile)
	const credential = "0123456789abcdef0123456789abcdef"

	first := nodeReporter(t)
	first.CaptureFailure(t.Context(), "process_panic", privateError{}) // before it knows its server
	first.UseServer(listener.URL, credential, listener.Client(), path)
	first.Close()
	kept, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(kept), credential) {
		t.Fatalf("what waits was not kept, or with the credential: %v", err)
	}

	server.set(true)
	second := nodeReporter(t)
	second.UseServer(listener.URL, credential, listener.Client(), path)
	second.CaptureFailure(t.Context(), "service_run", privateError{})
	second.Close()
	server.mu.Lock()
	defer server.mu.Unlock()
	if len(server.got) != 2 || server.auth != "Bearer "+credential {
		t.Fatalf("%d reports arrived, want both", len(server.got))
	}
	if r := server.got[0]; r.Component != Relay || r.Code != "process_panic" || r.ErrorType != "privateError" || r.Release != "2026.12.31.0" || r.SourceFile == "" {
		t.Fatalf("report %+v", r)
	}
	for _, private := range []string{"visitor", "203.0.113.9", "secret"} {
		if strings.Contains(server.raw+string(kept), private) {
			t.Fatalf("a report holds %q", private)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("reports that arrived are still kept")
	}
}

// However long the server is away, only so many wait, and stopping is not held up by a server that never answers.
func TestWaitingReportsAreBounded(t *testing.T) {
	stuck := make(chan struct{})
	listener := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-stuck:
		case <-r.Context().Done():
		}
	}))
	defer listener.Close()
	sender := NewNodeSender()
	defer func() {
		close(stuck)
		sender.sending <- struct{}{} // the drain under way has written its file, and none starts while the folder is removed
	}()
	report := valid()
	report.Component, report.Operation, report.Stage, report.Code = Edge, "service_lifecycle", "serve", "service_failed"
	if !report.ValidNode() || report.Valid() {
		t.Fatal("an edge's report must be valid for a node, and only for a node")
	}
	for range maxWaiting + 5 {
		sender.mu.Lock()
		if len(sender.waiting) < maxWaiting {
			sender.waiting = append(sender.waiting, waitingReport{report, time.Now()})
		}
		sender.mu.Unlock()
	}
	sender.UseServer(listener.URL, "credential", listener.Client(), filepath.Join(t.TempDir(), "waiting.json"))
	started := time.Now()
	if sender.Flush(200*time.Millisecond) || time.Since(started) > 2*time.Second {
		t.Fatalf("flush took %s", time.Since(started))
	}
	sender.Close()
	if len(sender.waiting) != maxWaiting {
		t.Fatalf("%d wait", len(sender.waiting))
	}
}

// Log lines go to the server in batches; those that found no server are counted in the next one, and a node's error text stays there.
func TestANodesLogLinesGoToItsServer(t *testing.T) {
	var mu sync.Mutex
	var got []reporting.Line
	up := false
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var sent NodeLines
		if !up || r.URL.Path != NodeLinesPath || json.NewDecoder(r.Body).Decode(&sent) != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		got = append(got, sent.Lines...)
	}))
	defer listener.Close()
	sender := NewNodeSender()
	defer sender.Close()
	sender.UseServer(listener.URL, "credential", listener.Client(), filepath.Join(t.TempDir(), reporting.ServerQueueFile))
	line := func() reporting.Line {
		return reporting.Line{Level: "info", Message: "started", Fields: map[string]string{"error": "text", "status": "200"}}
	}
	for range MaxNodeLines + 5 {
		sender.SendLine(line())
	}
	sender.Flush(time.Second)
	mu.Lock()
	up = true
	mu.Unlock()
	sender.SendLine(line())
	sender.Flush(time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got[0].Fields["error"] != "" || got[0].Fields["status"] != "200" || got[0].Fields[reporting.LinesDropped] != strconv.Itoa(MaxNodeLines+5) {
		t.Fatalf("%+v", got)
	}
}
