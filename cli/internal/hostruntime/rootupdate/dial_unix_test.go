//go:build !windows

package rootupdate

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// dialWork reaches the listener at statedir.WorkSocket(): with nothing bound
// there it fails without a connection, and with the test's own listener bound
// it returns a live connection to that listener. (The squatted-socket refusal
// needs a second account and lives in the root-only linux test.)
func TestDialWork(t *testing.T) {
	dir, err := os.MkdirTemp("", "pb-covrootupa-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv(localtestroot.EnvName, filepath.Clean(dir))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	conn, err := dialWork(ctx, "")
	cancel()
	if err == nil {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("dialWork reached a work socket that does not exist")
	}
	if conn != nil {
		_ = conn.Close()
		t.Fatal("dialWork returned a connection together with its dial error")
	}

	if err := os.MkdirAll(filepath.Dir(statedir.WorkSocket()), 0o755); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", statedir.WorkSocket())
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			select {
			case accepted <- struct{}{}:
			default:
			}
			defer conn.Close() // at the end: macOS names no peer that has hung up
		}
	}()

	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	conn, err = dialWork(ctx, "")
	cancel()
	if err != nil {
		t.Fatalf("dialWork refused the listener at statedir.WorkSocket(): %v", err)
	}
	if conn == nil {
		t.Fatal("dialWork returned a nil connection and no error")
	}
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		_ = conn.Close()
		t.Fatal("dialWork did not reach the listener at statedir.WorkSocket()")
	}
	_ = conn.Close()
}
