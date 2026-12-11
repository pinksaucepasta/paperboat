//go:build linux || darwin

package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/procdiag"
)

func covR2ControlAssertEmptyAnswer(t *testing.T, answer procdiag.Answer) {
	t.Helper()
	if len(answer.Data) != 0 || answer.Truncated || answer.Drops != nil || answer.Version != "" {
		t.Fatalf("answer = %+v, want the empty answer", answer)
	}
}

// Outside the host child there is no endpoint in memory: the peer must surface os.ErrNotExist, which the
// local daemon's diagnostic service reports as "hostd not running here" rather than a client failure.
func TestCovR2ControlHostdDiagnosticsWithoutEndpoint(t *testing.T) {
	covDaemonCmdSetHostChildEndpoint(t, "", nil)
	peer := hostdDiagnostics(runtime.GOOS, os.Geteuid())
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	answer, err := peer(ctx, procdiag.ProcessHostd, procdiag.ItemVersion)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v, want os.ErrNotExist", err)
	}
	covR2ControlAssertEmptyAnswer(t, answer)
}

// A set endpoint that hostdproto.NewClient refuses (socket not absolute, token not 32 bytes) or that
// cannot be dialed must propagate its own error, not be swallowed into an empty successful answer.
func TestCovR2ControlHostdDiagnosticsPropagatesClientErrors(t *testing.T) {
	token32 := bytes.Repeat([]byte{7}, 32)
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name    string
		socket  string
		token   []byte
		wantErr error // nil means: some error that is neither os.ErrNotExist nor ErrSocketConfig
	}{
		{"relative socket is refused by NewClient", "hostd.sock", token32, hostdproto.ErrSocketConfig},
		{"short token is refused by NewClient", filepath.Join(t.TempDir(), "hostd.sock"), token32[:31], hostdproto.ErrSocketConfig},
		{"undialable socket propagates the dial error", filepath.Join(blocker, "hostd.sock"), token32, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			covDaemonCmdSetHostChildEndpoint(t, test.socket, test.token)
			peer := hostdDiagnostics(runtime.GOOS, os.Geteuid())
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			answer, err := peer(ctx, procdiag.ProcessHostd, procdiag.ItemVersion)
			if err == nil {
				t.Fatal("err = nil, want the client/dial error propagated")
			}
			if test.wantErr != nil {
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("err = %v, want %v", err, test.wantErr)
				}
			} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, hostdproto.ErrSocketConfig) {
				t.Fatalf("err = %v, want the dial error, not ErrNotExist/ErrSocketConfig", err)
			}
			covR2ControlAssertEmptyAnswer(t, answer)
		})
	}
}

// Against a real hostd the closure must forward process and item unchanged: hostd's own version item
// answers, the worker item is ErrNotReady while no worker is active, an invalid item is refused, and a
// wrong in-memory token is not quietly replaced with a working one.
func TestCovR2ControlHostdDiagnosticsRealServer(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pbhdiag-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	token := bytes.Repeat([]byte{7}, 32)
	socket := filepath.Join(root, "run", "hostd.sock")
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: socket, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Geteuid(), GID: os.Getegid(), Token: token, APIMin: 1, APIMax: 1})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := server.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listener) }()
	t.Cleanup(func() { cancel(); <-served })

	covDaemonCmdSetHostChildEndpoint(t, socket, token)
	peer := hostdDiagnostics(runtime.GOOS, os.Geteuid())
	callCtx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()

	answer, err := peer(callCtx, procdiag.ProcessHostd, procdiag.ItemVersion)
	if err != nil {
		t.Fatalf("hostd version: err = %v", err)
	}
	if answer.Version != buildinfo.Version || len(answer.Data) != 0 || answer.Drops != nil || !answer.Valid() {
		t.Fatalf("hostd version: answer = %+v, want version %q only", answer, buildinfo.Version)
	}

	answer, err = peer(callCtx, procdiag.ProcessWorker, procdiag.ItemVersion)
	if !errors.Is(err, hostdproto.ErrNotReady) {
		t.Fatalf("worker version with no active worker: err = %v, want ErrNotReady", err)
	}
	covR2ControlAssertEmptyAnswer(t, answer)

	answer, err = peer(callCtx, procdiag.ProcessHostd, "cov-r2-control-invalid-item")
	if !errors.Is(err, hostdproto.ErrInvalidFrame) {
		t.Fatalf("invalid item: err = %v, want ErrInvalidFrame", err)
	}
	covR2ControlAssertEmptyAnswer(t, answer)

	covDaemonCmdSetHostChildEndpoint(t, socket, bytes.Repeat([]byte{8}, 32))
	answer, err = peer(callCtx, procdiag.ProcessHostd, procdiag.ItemVersion)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrong token: err = %v, want the propagated authentication/transport failure", err)
	}
	covR2ControlAssertEmptyAnswer(t, answer)
}
