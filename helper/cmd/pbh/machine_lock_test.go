package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

func TestWaitNodeConfigNamesTheLockHolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(filepath.Join(dir, ".selfhost.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	_, err = waitNodeConfig(context.Background(), dir, 200*time.Millisecond)
	var said commandError
	if !errors.As(err, &said) || !strings.Contains(said.Error(), fmt.Sprintf("(process %d)", os.Getpid())) {
		t.Fatalf("a held node lock says %v", err)
	}
	// pbh apply without named parts says the same, not that the parts are missing.
	if _, err := nodeAdded(context.Background(), dir, 200*time.Millisecond); !errors.As(err, &said) || !strings.Contains(said.Error(), "still changing this machine's node") {
		t.Fatalf("pbh apply beside another pbh says %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if added, err := nodeAdded(context.Background(), dir, 200*time.Millisecond); added || err != nil {
		t.Fatalf("a machine without a node: %t, %v", added, err)
	}
}

func TestAnUnknownSystemErrorIsNamed(t *testing.T) {
	for want, fault := range map[string]reporting.Fault{
		syscall.EWOULDBLOCK.Error(): {Cause: "system_error", Errno: int(syscall.EWOULDBLOCK)},
		"connection_refused":        {Cause: "connection_refused", Errno: int(syscall.ECONNREFUSED)},
	} {
		if got := causeWords(fault); got != want {
			t.Errorf("%+v is shown as %q, want %q", fault, got, want)
		}
	}
}
