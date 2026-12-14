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

// paperboatd gives the host child an overlapped named-pipe handle (service.newSupervisorPipe). Stopping the child
// must end the part's pending read.
func TestHostChildSupervisorPipeStopsOnAnOverlappedPipe(t *testing.T) {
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
	child, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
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
		done <- runSupervisorPipe(ctx, pipe, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, nil)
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

// paperboatd stops the host child by disconnecting its pipe end (service closePipe). The child must take that as
// paperboatd gone, not as a failure: it was reported as "No process is on the other end of the pipe" (2026-12-14).
func TestHostChildSupervisorPipeEndsWhenPaperboatdDisconnects(t *testing.T) {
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
	child, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PAPERBOAT_SUPERVISOR_HANDLE", strconv.FormatUint(uint64(child), 10))
	pipe := supervisorPipe()
	if pipe == nil {
		_ = windows.CloseHandle(child)
		t.Fatal("the pipe handle was not taken as the supervisor pipe")
	}
	done := make(chan error, 1)
	go func() {
		done <- runSupervisorPipe(t.Context(), pipe, func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, nil)
	}()
	time.Sleep(100 * time.Millisecond) // the part is now blocked reading the pipe
	if err := windows.DisconnectNamedPipe(server); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, errSupervisorGone) {
			t.Fatalf("err = %v, want errSupervisorGone", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the supervisor pipe part did not end when paperboatd disconnected")
	}
}
