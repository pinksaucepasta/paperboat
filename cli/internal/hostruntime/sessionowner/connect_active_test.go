package sessionowner

import (
	"context"
	"errors"
	"strings"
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

// A sessions process that cannot be started is started once (the start waits for it, bounded), and the error
// names the step and what to do, keeps the start's own cause and still reads as an unavailable owner.
func TestActiveOwnerThatCannotStartSaysWhatToDo(t *testing.T) {
	oldWait, oldGrace := waitOwner, activeOwnerGrace
	t.Cleanup(func() { waitOwner, activeOwnerGrace = oldWait, oldGrace })
	activeOwnerGrace = 10 * time.Millisecond
	waitOwner = func(ctx context.Context, d Descriptor) (*workloadbridge.Client, error) {
		<-ctx.Done()
		return nil, errors.Join(ctx.Err(), session.ErrOwnerUnavailable)
	}
	attempts := 0
	cause := errors.New("fork/exec /usr/local/libexec/paperboat/pb: no such file or directory")
	_, err := connectActiveOwner(context.Background(), Descriptor{Generation: "g1"}, func(context.Context, string) error { attempts++; return cause })
	if attempts != 1 || !errors.Is(err, ErrSessionsNotStarted) || !errors.Is(err, cause) || !errors.Is(err, session.ErrOwnerUnavailable) {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
	if message := err.Error(); !strings.Contains(message, "pb service restart") || strings.Contains(message, "updater") {
		t.Fatalf("message %q", message)
	}
}
