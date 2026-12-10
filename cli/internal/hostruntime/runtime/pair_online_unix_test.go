//go:build darwin || linux

package runtime

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// An elevated pb pair reads these files in the login user's runtime directory: a symlink or a FIFO put there is
// refused at once, never followed and never waited on. Mutation: open with os.Open (follows the link; blocks on the
// FIFO until the test times out) or drop the regular-file check.
func TestPairStateFilesRefuseLinksAndFIFOs(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "elsewhere.json")
	if err := os.WriteFile(target, []byte(`{"schema":"paperboat.server-heartbeat/v1","worker_generation":9}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, ServerHeartbeatReceiptPath(root)); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 0); online || err == nil {
		t.Fatalf("symlinked receipt: online=%t err=%v", online, err)
	}
	if err := syscall.Mkfifo(filepath.Join(runtimeDir, "worker-boot.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := WorkerGeneration(root)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO boot record was read")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a FIFO boot record blocked")
	}
}
