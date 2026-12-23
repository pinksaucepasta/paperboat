package leasedispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/runtimeattachment"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
)

func timingDispatcher(t *testing.T, server *httptest.Server, log *bytes.Buffer) *Dispatcher {
	t.Helper()
	provider, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	dispatcher, err := New(Config{Resolver: &testRouteResolver{route: MachineRoute{EnvironmentID: "env_1", BaseURL: server.URL}}, Signer: provider, Issuer: "issuer", Client: server.Client(), Timeout: 10 * time.Second, Now: func() time.Time { return now }, Logger: slog.New(slog.NewJSONHandler(log, nil))})
	if err != nil {
		t.Fatal(err)
	}
	return dispatcher
}

// The caller's deadline equals the dispatch timeout in production and starts first. The dispatch must end
// early enough for the caller to answer with the dispatch's own timeout, and say where it hung.
func TestDispatchTimeoutEndsBeforeCallerDeadlineAndSaysWhereItHung(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	var log bytes.Buffer
	dispatcher := timingDispatcher(t, server, &log)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	_, err := dispatcher.Dispatch(ctx, testDispatchRequest())
	var failure *DispatchError
	if !errors.As(err, &failure) || failure.Code != "timeout" {
		t.Fatalf("error = %v", err)
	}
	if ctx.Err() != nil {
		t.Fatal("the dispatch used up the caller's deadline; no time is left to answer")
	}
	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("log lines = %d: %s", len(lines), log.String())
	}
	var line map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &line); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{"level": "WARN", "msg": "tunnel dispatch failed", "stage": "await_response", "error_class": "timeout", "cause": "deadline_exceeded", "machine_id": "machine_1", "correlation_id": "cor_1", "edge_ip": "127.0.0.1", "attempts": float64(1), "dns_ms": float64(-1)} {
		if line[key] != want {
			t.Errorf("%s = %v, want %v", key, line[key], want)
		}
	}
	for _, key := range []string{"route_resolve_ms", "connect_ms", "tls_ms", "write_ms", "first_byte_ms", "total_ms", "budget_ms"} {
		if value, ok := line[key].(float64); !ok || value < 0 {
			t.Errorf("%s = %v", key, line[key])
		}
	}
	if line["first_byte_ms"].(float64) < 500 {
		t.Errorf("the hanging stage was not measured: %v", line["first_byte_ms"])
	}
	for _, secret := range []string{"acct_1", "user_1", "127.0.0.1:3000", "Bearer", "tunnel.example.test", server.URL} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("log carries %q", secret)
		}
	}
	tags := failure.DispatchTags()
	if tags["dispatch_stage"] != "await_response" || tags["dispatch_edge_ip"] != "127.0.0.1" || tags["dispatch_first_byte_ms"] == "" {
		t.Fatalf("tags = %v", tags)
	}
}

func TestDispatchLogsOnlySlowOrFailedDispatches(t *testing.T) {
	request := testDispatchRequest()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
	}))
	defer server.Close()
	var log bytes.Buffer
	dispatcher := timingDispatcher(t, server, &log)
	if _, err := dispatcher.Dispatch(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if log.Len() != 0 {
		t.Fatalf("a fast success was logged: %s", log.String())
	}
	dispatcher.slow = 0
	if _, err := dispatcher.Dispatch(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), `"level":"INFO","msg":"tunnel dispatch slow"`) || !strings.Contains(log.String(), `"stage":"done"`) || !strings.Contains(log.String(), `"conn_reused":true`) {
		t.Fatalf("slow success = %s", log.String())
	}
}

// A dispatch that hangs on a pooled connection opens no connection; the line must still say which edge it used
// and that the connection came idle from the pool.
func TestDispatchTimeoutOnPooledConnectionSaysItWasReused(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		request := testDispatchRequest()
		var hang atomic.Bool
		release := make(chan struct{})
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			if hang.Load() {
				<-release
				return
			}
			_ = json.NewEncoder(w).Encode(tunnellease.DispatchOutcome{Schema: tunnellease.Schema, Kind: tunnellease.LeaseDispatchKind, TunnelID: request.TunnelID, OperationID: request.OperationID, State: "accepted", Generation: request.ExpectedGeneration})
		}))
		server.EnableHTTP2 = http2
		server.StartTLS()
		var log bytes.Buffer
		dispatcher := timingDispatcher(t, server, &log)
		dispatcher.rememberEdge(runtimeattachment.EdgeCandidate{NodeID: "node_1", Address: "127.0.0.1"})
		if _, err := dispatcher.Dispatch(context.Background(), request); err != nil {
			t.Fatal(err)
		}
		hang.Store(true)
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		_, err := dispatcher.Dispatch(ctx, request)
		cancel()
		close(release)
		server.Close()
		if err == nil {
			t.Fatalf("http2=%t: the hung dispatch succeeded", http2)
		}
		for _, want := range []string{`"conn_reused":true`, `"stage":"await_response"`, `"edge_ip":"127.0.0.1"`, `"edge_node_id":"node_1"`, `"attempts":0`, `"connect_ms":-1`} {
			if !strings.Contains(log.String(), want) {
				t.Errorf("http2=%t: missing %s in %s", http2, want, log.String())
			}
		}
		if !http2 && !strings.Contains(log.String(), `"conn_was_idle":true`) {
			t.Errorf("an idle pooled connection was not reported: %s", log.String())
		}
	}
}
