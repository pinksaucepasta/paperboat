//go:build windows

package rootupdate

import (
	"context"
	"fmt"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// Restores main 15fc66e584 TestOpenConnectionsOverAMissingPipeCountsNone: no host child listening on the work pipe
// is a failed probe, not an open connection, so the update's idle wait goes on at once.
func TestOpenConnectionsOverAMissingPipeCountsNone(t *testing.T) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	original := workPipe
	t.Cleanup(func() { workPipe = original })
	workPipe = func(string) string {
		return fmt.Sprintf(`\\.\pipe\paperboat-rootupdate-absent-%d`, windows.GetCurrentProcessId())
	}
	probe := HostBusy(user.User.Sid.String())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if busy, _, err := probe(ctx); busy || err == nil {
		t.Fatalf("a missing pipe answered busy=%v err=%v", busy, err)
	}
	updater := New(Deps{Busy: probe, BusyLimit: 50 * time.Millisecond, BusyPoll: 5 * time.Millisecond})
	if idle, reason := updater.waitIdle(ctx); !idle {
		t.Fatalf("a missing pipe held the update for %q", reason)
	}
}
