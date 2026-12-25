//go:build darwin || linux

package runtime

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A pipe in the announcement's place is refused before it is opened: the open would hold the worker's start.
func TestMachineServicesHandoverNeverOpensAPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), machineServicesHandoverFile)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() {
		_, err := readMachineServicesHandover(path)
		read <- err
	}()
	select {
	case err := <-read:
		if err == nil {
			t.Fatal("a pipe was read as an announcement")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reading the announcement waits on a pipe")
	}
}
