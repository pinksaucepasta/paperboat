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
}
