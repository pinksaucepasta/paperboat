package daemoncmd

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// paperboatd gives the host child a synchronous named-pipe handle (service.newSupervisorPipe). Stopping the child
// must end the part's pending read; Go's Close cancels pipe I/O with CancelIoEx (internal/poll FD.Close).
func TestHostChildSupervisorPipeStopsOnASynchronousPipe(t *testing.T) {
	random := make([]byte, 16)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(`\\.\pipe\paperboat-supervisor-test-` + hex.EncodeToString(random))
	if err != nil {
		t.Fatal(err)
	}
	server, err := windows.CreateNamedPipe(name, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(server) })
	child, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_SUPERVISOR_HANDLE", strconv.FormatUint(uint64(child), 10))
	pipe := supervisorPipe()
	if pipe == nil {
		_ = windows.CloseHandle(child)
		t.Fatal("the pipe handle was not taken as the supervisor pipe")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runSupervisorPipe(ctx, pipe, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
	}()
	time.Sleep(100 * time.Millisecond) // the part is now blocked reading the pipe
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the supervisor pipe part did not stop: Close did not end its read")
	}
}
