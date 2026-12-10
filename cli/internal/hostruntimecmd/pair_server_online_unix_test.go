//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// readyHostAdmin answers every status with host_ready, as the new host child's work socket listens long before hostd
// registered online with the server; onStatus runs on each status call with its number.
func readyHostAdmin(t *testing.T, onStatus func(int)) *int {
	t.Helper()
	old := adminCall
	t.Cleanup(func() { adminCall = old })
	statuses := 0
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpStatus {
			return adminapi.Response{OK: true}, nil
		}
		statuses++
		onStatus(statuses)
		result, _ := json.Marshal(adminapi.Status{HostReady: true, Online: true})
		return adminapi.Response{OK: true, Result: result}, nil
	}
	return &statuses
}

// pb pair says done only once the server sees the machine online: a host child that is ready but whose first runtime
// observation the server has not accepted keeps pair waiting, and a receipt left by the host child before the restart
// does not count. Mutation: return on host_ready alone (the 1-4 s offline window after pair, e2e_update_matrix) and
// pair returns at the first status; drop the since comparison and the old host's receipt passes at the first status.
func TestRestartEnrolledHostWaitsForServerOnline(t *testing.T) {
	stateRoot := t.TempDir()
	writeServerHeartbeat(t, stateRoot, time.Now().Add(-time.Minute)) // the old host child's last accepted observation
	statuses := readyHostAdmin(t, func(n int) {
		if n == 3 {
			writeServerHeartbeat(t, stateRoot, time.Now())
		}
	})
	if err := restartEnrolledHost(t.Context(), stateRoot); err != nil {
		t.Fatal(err)
	}
	if *statuses != 3 {
		t.Fatalf("pair returned after %d status answers, want 3 (the first after the server accepted the host)", *statuses)
	}
}

// A machine the server never sees online fails pair within the existing bound, naming that step and pb doctor; its
// enrollment resume is kept, so pb pair again finishes it. Mutation: report the host as not ready here, or drop the
// timeout branch, and the message (or the bound) is wrong.
func TestRestartEnrolledHostServerNeverSeesOnline(t *testing.T) {
	readyHostAdmin(t, func(int) {})
	ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := restartEnrolledHost(ctx, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "the Paperboat server has not seen this machine online after enrollment") || !strings.Contains(err.Error(), "run `pb doctor`") {
		t.Fatalf("err = %v", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("pair waited %s past its bound", elapsed)
	}
}
