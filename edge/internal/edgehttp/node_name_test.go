package edgehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/forward"
	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
)

const testNodeID = "node_11111111-2222-4333-8444-555555555555"

func withNodeName(t *testing.T, name string) {
	t.Helper()
	SetNode(name, testNodeID)
	t.Cleanup(func() { SetNode("", "") })
}

// A visitor's error page names the edge node that answered, next to the reference, in the page, the headers and the
// log line, and the reference keeps its support_<uuid> form.
func TestErrorPageNamesTheAnsweringNode(t *testing.T) {
	withNodeName(t, "europe-helsinki-1")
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
	if got := w.Header().Get(nodeHeader); got != "europe-helsinki-1" {
		t.Fatalf("%s = %q, want europe-helsinki-1", nodeHeader, got)
	}
	if want := `Reference <code class="ref">` + ref + `</code> · Node <code class="ref">europe-helsinki-1</code> · `; !strings.Contains(w.Body.String(), want) {
		t.Fatalf("page footer lacks %q: %q", want, w.Body.String())
	}
	if strings.Contains(w.Body.String(), testNodeID) || strings.Contains(fmt.Sprint(w.Header()), testNodeID) {
		t.Fatal("the internal node id reached the visitor")
	}
	var line struct {
		Reference, Node string
		NodeID          string `json:"node_id"`
	}
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil || line.Reference != ref || line.Node != "europe-helsinki-1" || line.NodeID != testNodeID {
		t.Fatalf("log line %q (err %v) lacks reference %s and node europe-helsinki-1", logged.String(), err, ref)
	}
}

// The machine-readable refusal carries the node too, as a header and a member of the problem document.
func TestRefusalNamesTheAnsweringNode(t *testing.T) {
	withNodeName(t, "europe-helsinki-1")
	w := httptest.NewRecorder()
	writeRefusal(w, httptest.NewRequest("GET", "https://app.example.test/", nil), 429, "edge_rate_limited", "Too many requests", "Wait.", time.Second)
	var body problem
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Node != "europe-helsinki-1" || w.Header().Get(nodeHeader) != "europe-helsinki-1" {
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
	withNodeName(t, "europe-helsinki-1")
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
	if !listener.forwardVisitor(&ForwardHooks{Forwarder: dir}, server, server, "app.example.test", false) {
		t.Fatal("visitor was not forwarded")
	}
	var line struct {
		Msg, Node, Holders, Name string
		NodeID                   string `json:"node_id"`
	}
	if err := json.Unmarshal(logged.Bytes(), &line); err != nil || line.Msg != "preview_forwarded" || line.Node != "europe-helsinki-1" || line.NodeID != testNodeID || line.Holders != "peer" || line.Name == "" {
		t.Fatalf("log line %q (err %v)", logged.String(), err)
	}
	if strings.Contains(logged.String(), "app.example.test") {
		t.Fatalf("log line holds the clear name: %q", logged.String())
	}
}

// noHolder is a peer list that has no holder for the name: the visitor gets the not-found page.
type noHolder struct{}

func (noHolder) Holders(string) []string { return []string{"peer"} }
func (noHolder) Forward(context.Context, net.Conn, string) error {
	return &forward.Failure{Stage: forward.StageLookup, Err: forward.ErrNoHolder}
}

// The branded pages the listener serves itself (not-found, 503) bypass the request handler, yet carry the same node
// header the probe reads, naming the node that answered.
func TestBrandedPageNamesTheAnsweringNode(t *testing.T) {
	withNodeName(t, "europe-helsinki-1")
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
	defer registry.Close()
	shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, func(string) bool { return false }, "", nil, nil, nil)
	shared.ServeUnknownNamesWithPage(serverTLS)
	shared.SetForwarding(ForwardHooks{Forwarder: noHolder{}})
	server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	defer server.Close()
	go server.ServeTLS(shared, "", "")
	client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
	}}}
	response, err := client.Get("https://" + match.Host + "/")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNotFound || response.Header.Get(edgeNodeHeader) != testNodeID {
		t.Fatalf("status %d, %s = %q, want 404 and %s", response.StatusCode, edgeNodeHeader, response.Header.Get(edgeNodeHeader), testNodeID)
	}
}
