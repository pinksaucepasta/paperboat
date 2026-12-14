//go:build linux || darwin

package daemoncmd

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// paperboatd hands the host child a blocking socket (exec.Cmd.ExtraFiles). Its part must still end when the host
// child stops, or every failed start waited the whole stop limit (e2e container, 2026-12-10: "the host child's parts
// did not stop within 45s: 1 part(s)").
func TestHostChildSupervisorPipeStopsOnABlockingSocket(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	parent := os.NewFile(uintptr(fds[0]), "paperboatd-end")
	t.Cleanup(func() { _ = parent.Close() })
	pipe := supervisorFile(fds[1])
	if pipe == nil {
		t.Fatal("a socket was not taken as the supervisor pipe")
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
