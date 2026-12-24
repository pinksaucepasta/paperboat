//go:build !windows

package rootupdate

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// serveWorkSocket answers every work-socket request with status and body.
func serveWorkSocket(t *testing.T, status int, body string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "pb-gate-refusal-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv(localtestroot.EnvName, filepath.Clean(dir))
	if err := os.MkdirAll(filepath.Dir(statedir.WorkSocket()), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", statedir.WorkSocket())
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
}

// A work socket whose worker is in a handover answers 503 update_gate_not_ready: ErrGateNotReady (wait), while a
// plain 503 (no worker at all) stays "nothing to drain".
func TestHostGateReadsNotReadyApartFromNoWorker(t *testing.T) {
	serveWorkSocket(t, http.StatusServiceUnavailable, `{"schema":"paperboat.local/v1","code":"`+localapi.UpdateGateNotReadyCode+`","message":"handover","request_id":"r"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := HostGate("")(ctx, hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget}); !errors.Is(err, ErrGateNotReady) {
		t.Fatalf("err = %v, want ErrGateNotReady", err)
	}
}

func TestHostGateReadsADrainTimeout(t *testing.T) {
	serveWorkSocket(t, http.StatusConflict, `{"schema":"paperboat.local/v1","code":"`+localapi.UpdateGateDrainTimeoutCode+`","message":"open","request_id":"r"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := HostGate("")(ctx, hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget}); !errors.Is(err, ErrGateDrainTimeout) || !errors.Is(err, ErrGateRefused) {
		t.Fatalf("err = %v", err)
	}
}

func TestHostGateReadsNoWorkerAsUnavailable(t *testing.T) {
	serveWorkSocket(t, http.StatusServiceUnavailable, `{"schema":"paperboat.local/v1","code":"unavailable","message":"the host has no worker running","request_id":"r"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := HostGate("")(ctx, hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget}); err == nil || errors.Is(err, ErrGateNotReady) || errors.Is(err, ErrGateRefused) {
		t.Fatalf("err = %v, want a plain error (nothing to drain)", err)
	}
}

// A refusal names its reason: the work socket's 409 body (localapi writeError: a top-level "message") reaches the
// error pb install prints, which said only "the Paperboat host refused the update: " before.
func TestHostGateRefusalCarriesTheWorkSocketMessage(t *testing.T) {
	serveWorkSocket(t, http.StatusConflict, `{"schema":"paperboat.local/v1","code":"update_gate_refused","message":"a transfer is still running","request_id":"req_1"}`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := HostGate("")(ctx, hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget})
	if !errors.Is(err, ErrGateRefused) || !strings.Contains(err.Error(), "a transfer is still running") {
		t.Fatalf("err = %v, want ErrGateRefused naming the work socket's message", err)
	}
}
