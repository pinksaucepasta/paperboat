//go:build windows

package hostruntimecmd

import (
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
)

// Windows pb pair says done only once the server sees the new host online, as on Linux and macOS: enrolled is not
// enough, and the old service's goodbye receipt (generation 3, the hostd that ran before the install) does not count
// however late it lands; the new hostd's (4) does. Never seen online fails within the bound, naming the step and
// pb doctor. Mutation: return on the runtime identity alone, or accept the old generation, and the first poll returns.
func TestWaitWindowsEnrolledWaitsForServerOnline(t *testing.T) {
	load := windowsLoadIdentity
	t.Cleanup(func() { windowsLoadIdentity = load })
	stateRoot := t.TempDir()
	polls := 0
	windowsLoadIdentity = func(string, time.Time) (enrollment.RuntimeIdentity, error) {
		switch polls++; polls {
		case 1:
			writeServerHeartbeat(t, stateRoot, 3)
		case 3:
			writeServerHeartbeat(t, stateRoot, 4)
		}
		return enrollment.RuntimeIdentity{MachineID: "m1"}, nil
	}
	identity, err := waitWindowsEnrolled(t.Context(), stateRoot, 3, 10*time.Second, 250*time.Millisecond)
	if err != nil || identity.MachineID != "m1" || polls != 3 {
		t.Fatalf("identity %+v, err %v after %d polls; want m1 after 3", identity, err, polls)
	}

	_, err = waitWindowsEnrolled(t.Context(), t.TempDir(), 0, 800*time.Millisecond, 250*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "the Paperboat server has not seen it online") || !strings.Contains(err.Error(), "run pb doctor") {
		t.Fatalf("never online: %v", err)
	}
}
