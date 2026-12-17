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
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// A refusal names its reason: the work socket's 409 body (localapi writeError: a top-level "message") reaches the
// error pb install prints, which said only "the Paperboat host refused the update: " before.
func TestHostGateRefusalCarriesTheWorkSocketMessage(t *testing.T) {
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
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"schema":"paperboat.local/v1","code":"update_gate_refused","message":"a transfer is still running","request_id":"req_1"}`))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = HostGate("")(ctx, hostdproto.UpdateGateRequest{Operation: hostdproto.UpdateGateTarget})
	if !errors.Is(err, ErrGateRefused) || !strings.Contains(err.Error(), "a transfer is still running") {
		t.Fatalf("err = %v, want ErrGateRefused naming the work socket's message", err)
	}
}
