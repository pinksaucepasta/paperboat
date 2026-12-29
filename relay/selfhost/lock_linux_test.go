package selfhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWaitConfigWaitsForTheLockHolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	held, err := lockState(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	_, err = WaitConfig(context.Background(), dir, 2*lockPoll)
	var busy *BusyError
	if !errors.As(err, &busy) {
		t.Fatalf("a held lock returned %v", err)
	}
	if !strings.Contains(busy.Holder, fmt.Sprintf("(process %d)", os.Getpid())) {
		t.Fatalf("holder = %q", busy.Holder)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := WaitConfig(ctx, dir, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait returned %v", err)
	}

	time.AfterFunc(2*lockPoll, func() { held.Close() })
	// Past the lock, the empty directory has no installation.
	if _, err := WaitConfig(context.Background(), dir, 10*time.Second); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a released lock returned %v", err)
	}
}
