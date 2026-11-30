package tunnelmanager

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/inspector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type lockedOutput struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *lockedOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

// captureOriginLines gives the test its own limiter and returns what the origin diagnostic logger wrote.
func captureOriginLines(t *testing.T) func() []string {
	t.Helper()
	output := &lockedOutput{}
	priorLogger, priorLimit := originDiagnosticLogger, streamFailures
	originDiagnosticLogger, streamFailures = slog.New(slog.NewTextHandler(output, nil)), reporting.NewStreamFailureLog()
	t.Cleanup(func() { originDiagnosticLogger, streamFailures = priorLogger, priorLimit })
	return func() []string {
		output.mu.Lock()
		defer output.mu.Unlock()
		return strings.FieldsFunc(output.text.String(), func(r rune) bool { return r == '\n' })
	}
}

func servePublicOnce(t *testing.T, origin string) []byte {
	t.Helper()
	transport := &OriginHTTPTransport{}
	t.Cleanup(transport.CloseIdleConnections)
	forwarder := OriginStreamForwarder{Transport: transport, Inspector: inspector.NewStore()}
	identity := CaptureIdentity{ResourceID: "preview_line", ResourceGeneration: 1, RouteGeneration: 1, TargetGeneration: 1, ExpiresAt: time.Now().Add(time.Minute)}
	server, client := net.Pipe()
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		_ = forwarder.ServePublicHTTP(ctx, server, bufio.NewReader(server), inspectorTestRoute(origin), identity)
	}()
	if _, err := io.WriteString(client, "GET /private?token=secret HTTP/1.1\r\nHost: secret.example.test\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(client)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	return response
}

func TestFailedOriginStreamIsLoggedOnceAndACleanOneIsNot(t *testing.T) {
	lines := captureOriginLines(t)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer origin.Close()
	if response := servePublicOnce(t, origin.Listener.Addr().String()); !strings.Contains(string(response), "200 OK") {
		t.Fatalf("response = %q", response)
	}
	if got := lines(); len(got) != 0 {
		t.Fatalf("a clean stream logged: %v", got)
	}
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := closed.Addr().String()
	_ = closed.Close()
	if response := servePublicOnce(t, address); !strings.Contains(string(response), "502 Bad Gateway") {
		t.Fatalf("response = %q", response)
	}
	got := lines()
	if len(got) != 1 {
		t.Fatalf("failed-stream lines = %v", got)
	}
	route := inspectorTestRoute(address)
	for _, want := range []string{"level=WARN", "msg=stream_failed", "stream=device_origin", "route_id=" + route.ID, "stage=origin_roundtrip", "reason=", "bytes_in=", "bytes_out=", "duration_ms="} {
		if !strings.Contains(got[0], want) {
			t.Errorf("line missing %q: %s", want, got[0])
		}
	}
	if strings.Contains(got[0], "secret") || strings.Contains(got[0], address) {
		t.Fatalf("line carries request detail: %s", got[0])
	}
}

func TestOriginStreamEndWritesOneLineForItsFirstFailure(t *testing.T) {
	lines := captureOriginLines(t)
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	for _, c := range []struct {
		name   string
		parent context.Context
		stages []string
		cause  error
		result error
		want   string
	}{
		{name: "clean", parent: t.Context()},
		{name: "closed by a side", parent: t.Context(), result: errors.Join(nil, net.ErrClosed)},
		{name: "upgrade closed", parent: t.Context(), stages: []string{"http_write"}, cause: errors.Join(io.ErrClosedPipe, &net.OpError{Op: "read", Err: net.ErrClosed})},
		{name: "forwarder stopping", parent: stopped, stages: []string{"http_write"}, cause: io.ErrUnexpectedEOF},
		{name: "ingress", parent: t.Context(), stages: []string{"ingress_authority_binding", "http_write"}, cause: connectorprotocol.ErrIngressDenied, want: "stage=ingress_authority_binding"},
		{name: "unrecorded", parent: t.Context(), result: io.ErrUnexpectedEOF, want: "stage=tcp_forward"},
		{name: "route full", parent: t.Context(), stages: []string{"route_permit"}, cause: errRoutePermit, want: "reason=route_full"},
	} {
		before := len(lines())
		ctx, end := beginOriginStream(c.parent, "route_"+strings.ReplaceAll(c.name, " ", "_"), "tcp_public", "request_1")
		for _, stage := range c.stages {
			logOriginStreamFailure(ctx, stage, c.cause)
		}
		end.finish(c.parent, "tcp_forward", c.result)
		got := lines()[before:]
		if c.want == "" && len(got) != 0 || c.want != "" && (len(got) != 1 || !strings.Contains(got[0], c.want)) {
			t.Errorf("%s: lines = %v, want %q", c.name, got, c.want)
		}
	}
}

func TestIngressRefusalInAServedStreamIsOneLine(t *testing.T) {
	lines := captureOriginLines(t)
	ctx, end := beginOriginStream(t.Context(), "route_ingress", "http_browser", "request_1")
	input, stream := net.Pipe()
	defer stream.Close()
	go func() {
		_, _ = input.Write([]byte("not a decision\n"))
		_ = input.Close()
	}()
	_, _, err := (OriginStreamForwarder{}).admitIngress(ctx, stream, connectorprotocol.StreamOpen{}, inspectorTestRoute("127.0.0.1:3000"))
	if err == nil {
		t.Fatal("ingress admitted")
	}
	end.finish(t.Context(), "ingress", err)
	got := lines()
	if len(got) != 1 || !strings.Contains(got[0], "msg=stream_failed") || !strings.Contains(got[0], "stage=ingress_decision_read") {
		t.Fatalf("lines = %v", got)
	}
}
