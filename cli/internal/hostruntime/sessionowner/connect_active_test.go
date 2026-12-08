package sessionowner

import (
	"context"
	"errors"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/workloadbridge"
)

// A session owner that starts after hostd (boot, pb service start) must not fail hostd's first start.
func TestActiveOwnerThatStartsLateIsWaitedForThenStarted(t *testing.T) {
	oldWait, oldGrace := waitOwner, activeOwnerGrace
	t.Cleanup(func() { waitOwner, activeOwnerGrace = oldWait, oldGrace })
	activeOwnerGrace = 10 * time.Millisecond
	started := false
	calls := 0
	waitOwner = func(ctx context.Context, d Descriptor) (*workloadbridge.Client, error) {
		calls++
		if !started {
			<-ctx.Done()
			return nil, errors.Join(ctx.Err(), session.ErrOwnerUnavailable)
		}
		return &workloadbridge.Client{}, nil
	}
	start := func(_ context.Context, generation string) error {
		if generation != "g1" {
			t.Fatalf("started %q", generation)
		}
		started = true
		return nil
	}
	client, err := connectActiveOwner(context.Background(), Descriptor{Generation: "g1"}, start)
	if err != nil || client == nil || !started || calls != 2 {
		t.Fatalf("client=%v err=%v started=%v calls=%d", client, err, started, calls)
	}
}

func TestActiveOwnerOtherFailuresAreNotRetried(t *testing.T) {
	oldWait := waitOwner
	t.Cleanup(func() { waitOwner = oldWait })
	waitOwner = func(context.Context, Descriptor) (*workloadbridge.Client, error) { return nil, ErrInvalid }
	if _, err := connectActiveOwner(context.Background(), Descriptor{Generation: "g1"}, func(context.Context, string) error {
		t.Fatal("an invalid owner must not be started")
		return nil
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

// GO-R: at boot or mid-update the updater's control socket may not exist yet; hostd waits for it instead of
// crash-looping, and a persistent absence fails with a message naming the updater.
func TestActiveOwnerWaitsForAMissingUpdaterSocket(t *testing.T) {
	oldWait, oldGrace, oldUpdater := waitOwner, activeOwnerGrace, updaterGrace
	t.Cleanup(func() { waitOwner, activeOwnerGrace, updaterGrace = oldWait, oldGrace, oldUpdater })
	activeOwnerGrace, updaterGrace = 10*time.Millisecond, 5*time.Second
	started := false
	waitOwner = func(ctx context.Context, d Descriptor) (*workloadbridge.Client, error) {
		if !started {
			<-ctx.Done()
			return nil, errors.Join(ctx.Err(), session.ErrOwnerUnavailable)
		}
		return &workloadbridge.Client{}, nil
	}
	attempts := 0
	missing := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.ENOENT)}
	start := func(context.Context, string) error {
		attempts++
		if attempts < 3 {
			return missing
		}
		started = true
		return nil
	}
	if client, err := connectActiveOwner(context.Background(), Descriptor{Generation: "g1"}, start); err != nil || client == nil || attempts != 3 {
		t.Fatalf("client=%v err=%v attempts=%d", client, err, attempts)
	}
	updaterGrace = 0
	started, attempts = false, 0
	_, err := connectActiveOwner(context.Background(), Descriptor{Generation: "g1"}, func(context.Context, string) error { attempts++; return missing })
	if err == nil || !strings.Contains(err.Error(), "updater was not running") || attempts != 1 {
		t.Fatalf("persistent absence: err=%v attempts=%d", err, attempts)
	}
}
