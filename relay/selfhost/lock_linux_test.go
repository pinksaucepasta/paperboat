package selfhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

func TestLockHolderPIDsMatchesDeviceAndInode(t *testing.T) {
	locks := strings.Join([]string{
		"1: FLOCK  ADVISORY  WRITE 100 08:02:4711 0 EOF",
		"2: POSIX  ADVISORY  WRITE 101 08:01:4711 0 EOF",
		"3: FLOCK  ADVISORY  WRITE 102 18:01:4711 0 EOF",
		"4: FLOCK  ADVISORY  WRITE 103 08:01:14711 0 EOF",
		"5: FLOCK  ADVISORY  WRITE 104 08:01:4711 0 EOF",
		"6: FLOCK  ADVISORY  WRITE 105 00:0a:4711 0 EOF",
		"7: FLOCK  ADVISORY  WRITE 106 103:02:4711 0 EOF",
		"8: FLOCK  ADVISORY  WRITE 107 08:01:4711 0 EOF",
	}, "\n")
	for _, c := range []struct {
		dev  uint64
		ino  uint64
		want []string
	}{
		{unix.Mkdev(0x08, 0x01), 4711, []string{"104", "107"}},
		{unix.Mkdev(0x00, 0x0a), 4711, []string{"105"}},
		{unix.Mkdev(0x103, 0x02), 4711, []string{"106"}},
		{unix.Mkdev(0x08, 0x03), 4711, nil},
	} {
		if got := lockHolderPIDs(locks, c.dev, c.ino); !slices.Equal(got, c.want) {
			t.Errorf("dev %#x ino %d: got %v, want %v", c.dev, c.ino, got, c.want)
		}
	}
}
