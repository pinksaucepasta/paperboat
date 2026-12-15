package edgehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
)

func withNodeName(t *testing.T, name string) {
	t.Helper()
	SetNodeName(name)
	t.Cleanup(func() { SetNodeName("") })
}

// A visitor's error page names the edge node that answered, next to the reference, in the page, the headers and the
// log line, and the reference keeps its support_<uuid> form.
func TestErrorPageNamesTheAnsweringNode(t *testing.T) {
	withNodeName(t, "eu-1")
	sampler := fourxxSample
	fourxxSample = &sampledLog{limit: 1 << 20}
	defer func() { fourxxSample = sampler }()
	var logged bytes.Buffer
	restore := edgetelemetry.CaptureLog(&logged)
	w := httptest.NewRecorder()
	writeErrorPage(w, 404, "")
	restore()
	ref := w.Header().Get(referenceHeader)
	if !supportReference.MatchString(ref) {
		t.Fatalf("reference %q is not support_<uuid>", ref)
	}
	if got := w.Header().Get(nodeHeader); got != "eu-1" {
		t.Fatalf("%s = %q, want eu-1", nodeHeader, got)
	}
	if want := `Reference <code class="ref">` + ref + `</code> · Node <code class="ref">eu-1</code> · `; !strings.Contains(w.Body.String(), want) {
		t.Fatalf("page footer lacks %q: %q", want, w.Body.String())
	}
	var line struct{ Reference, Node string }
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil || line.Reference != ref || line.Node != "eu-1" {
		t.Fatalf("log line %q (err %v) lacks reference %s and node eu-1", logged.String(), err, ref)
	}
}

// The machine-readable refusal carries the node too, as a header and a member of the problem document.
func TestRefusalNamesTheAnsweringNode(t *testing.T) {
	withNodeName(t, "eu-1")
	w := httptest.NewRecorder()
	writeRefusal(w, httptest.NewRequest("GET", "https://app.example.test/", nil), 429, "edge_rate_limited", "Too many requests", "Wait.", time.Second)
	var body problem
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Node != "eu-1" || w.Header().Get(nodeHeader) != "eu-1" {
		t.Fatalf("node header %q body %+v (err %v)", w.Header().Get(nodeHeader), body, err)
	}
}

// An edge with no node name (a test, not production: the node id is required) shows no empty Node field.
func TestErrorPageWithoutNodeNameShowsNoNode(t *testing.T) {
	withNodeName(t, "")
	w := httptest.NewRecorder()
	writeErrorPage(w, 404, "")
	if w.Header().Get(nodeHeader) != "" || strings.Contains(w.Body.String(), "Node ") {
		t.Fatalf("empty node shown: %v %q", w.Header(), w.Body.String())
	}
}

// A visitor passed to another node leaves a line on the forwarding edge naming itself and the holders, so a probe
// pinned to this edge is found here.
func TestForwardedVisitorLeavesALogLine(t *testing.T) {
	withNodeName(t, "eu-1")
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, nil)))
	defer slog.SetDefault(previous)
	sampler := forwardedSample
	forwardedSample = &sampledLog{limit: 1 << 20}
	defer func() { forwardedSample = sampler }()

	dir := &startingDir{seed: make(chan struct{})}
	close(dir.seed)
	dir.holds.Store(true)
	listener := &SharedTLSListener{ctx: context.Background()}
	server, client := net.Pipe()
	defer client.Close()
	if !listener.forwardVisitor(&ForwardHooks{Forwarder: dir}, server, server, "app.example.test") {
		t.Fatal("visitor was not forwarded")
	}
	var line struct{ Msg, Node, Holders, Name string }
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil || line.Msg != "preview_forwarded" || line.Node != "eu-1" || line.Holders != "peer" || line.Name == "" {
		t.Fatalf("log line %q (err %v)", logged.String(), err)
	}
	if strings.Contains(logged.String(), "app.example.test") {
		t.Fatalf("log line holds the clear name: %q", logged.String())
	}
}
