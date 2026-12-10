//go:build windows

package windowsopenssh

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The writers' lock is a file in the managed keys folder: a second writer waits for it, and gets it once released.
func TestAuthorizedKeysLockIsAFileInTheKeysFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	unlock, err := lockAuthorizedKeys(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "authorized_keys", ".lock")); err != nil {
		t.Fatalf("the lock file is not in the keys folder: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := lockAuthorizedKeys(ctx, root); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a second writer got the held lock: %v", err)
	}
	unlock()
	again, err := lockAuthorizedKeys(context.Background(), root)
	if err != nil {
		t.Fatalf("the released lock: %v", err)
	}
	again()
}
