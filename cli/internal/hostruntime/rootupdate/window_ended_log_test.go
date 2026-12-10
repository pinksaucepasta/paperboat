package rootupdate

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// PRODUCT BUG: restores main 15fc66e584 TestLogWindowEndedNamesTheReason
// (updated/preferences_anchor_test.go), whose behaviour is: a due automatic-update window that ends
// without installing logs why it ended (reason, local_time, version), so a missed update can be
// explained from the log (smoke 1127 AU3/AU3M). On the tip the no-update-available path
// (automaticCheck, rootupdate.go:407) falls through to endWindow (rootupdate.go:462), which logs only
// the generic line with local_time and version: no reason is named for this path. (The bad-version
// and cancelled-while-waiting paths do log their reasons first, at rootupdate.go:417 and :481.)
// Test only, by brief; the fix is for a writer: endWindow (or its callers) must name the reason.
//
// This test FAILS on the tip: the captured log has the window line, local_time and version, but no
// reason="no update available".
func TestLogWindowEndedNamesTheReason(t *testing.T) {
	h := setup(t, oldVersion)
	automaticReady(t, oldVersion) // enabled at 04:00, window pending for the running version
	var out bytes.Buffer
	h.deps.Log = slog.New(slog.NewTextHandler(&out, nil))
	h.source.found = false // no release for this machine: the window ends without installing

	result, err := New(h.deps).automaticCheck(context.Background())
	if err != nil || result.Updated || result.Version != oldVersion {
		t.Fatalf("result %+v, %v", result, err)
	}
	state, err := autoupdate.LoadMaintenanceState(updatePath(maintenanceName))
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending {
		t.Fatalf("window still pending after it ended: %+v", state)
	}
	for _, want := range []string{"automatic update window recorded without installing", `reason="no update available"`, "local_time=04:00", "version=" + oldVersion} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("log %q lacks %q", out.String(), want)
		}
	}
}
