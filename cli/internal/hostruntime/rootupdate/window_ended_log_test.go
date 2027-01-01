package rootupdate

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
)

// A due automatic-update window that ends without installing logs why, so a missed update can be
// explained.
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
