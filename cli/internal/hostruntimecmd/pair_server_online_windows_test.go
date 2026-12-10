//go:build windows

package hostruntimecmd

import (
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
)

// Windows pb pair says done only once the server sees the machine online, as on Linux and macOS: enrolled but not yet
// accepted by the server keeps it waiting; a receipt older than the install does not count; never seen online fails
// within the bound, naming the step and pb doctor. Mutation: return on the runtime identity alone and the first poll
// returns; drop the since comparison and the stale receipt passes.
func TestWaitWindowsEnrolledWaitsForServerOnline(t *testing.T) {
	load := windowsLoadIdentity
	t.Cleanup(func() { windowsLoadIdentity = load })
	stateRoot := t.TempDir()
	since := time.Now()
	writeServerHeartbeat(t, stateRoot, since.Add(-time.Minute)) // an earlier enrollment's host
	polls := 0
	windowsLoadIdentity = func(string, time.Time) (enrollment.RuntimeIdentity, error) {
		if polls++; polls == 3 {
			writeServerHeartbeat(t, stateRoot, time.Now())
		}
		return enrollment.RuntimeIdentity{MachineID: "m1"}, nil
	}
	identity, err := waitWindowsEnrolled(t.Context(), stateRoot, since, 10*time.Second, 250*time.Millisecond)
	if err != nil || identity.MachineID != "m1" || polls != 3 {
		t.Fatalf("identity %+v, err %v after %d polls; want m1 after 3", identity, err, polls)
	}

	_, err = waitWindowsEnrolled(t.Context(), t.TempDir(), time.Now(), 800*time.Millisecond, 250*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "the Paperboat server has not seen it online") || !strings.Contains(err.Error(), "run pb doctor") {
		t.Fatalf("never online: %v", err)
	}
}
