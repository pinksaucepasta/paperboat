//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// Main 15fc66e584 TestUnfinishedRestoreIsReportedAndRunsNoInventory (hostruntimecmd/install_running_inventory_unix_test.go:288),
// root side. A failed reinstall whose undo did not finish (here: the previous service never became ready again) is
// tagged service.ErrLifecycleRollbackIncomplete, so the root step exits RollbackIncompleteExitCode and pb says the
// restore did not finish instead of "approve administrator access"; a failed reinstall whose undo finished is not.
// Mutation that fails it: paperboatd_unix.go's undo loop joining `undoing %s: %w` without service.RollbackIncomplete.
func TestAFailedUndoIsReportedAsAnUnfinishedRestore(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.readyWait = 300 * time.Millisecond
	first := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(context.Background(), first, loginAccount, nil); err != nil {
		t.Fatal(err)
	}
	newer := filepath.Join(t.TempDir(), "pb-newer")
	if err := os.WriteFile(newer, []byte("#!/bin/sh\necho newer\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reinstall := ServiceRequest{Executable: newer, ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "2"}}
	restarts := 0
	run := h.run
	h.run = func(ctx context.Context, name string, args ...string) error {
		if strings.Join(args, " ") == "restart "+service.PaperboatdSystemdUnit {
			restarts++
		}
		return run(ctx, name, args...)
	}
	readyFrom := 1 << 30 // the restart from which the service is ready
	h.ready = func(context.Context) error {
		if restarts >= readyFrom {
			return nil
		}
		return errors.New("not ready")
	}

	err := h.install(context.Background(), reinstall, loginAccount, nil)
	if !errors.Is(err, service.ErrLifecycleRollbackIncomplete) || !strings.Contains(err.Error(), "undoing the previous service") {
		t.Fatalf("a reinstall whose previous service did not come back = %v, want an unfinished restore", err)
	}

	restarts, readyFrom = 0, 2 // the new version is not ready; the previous one is, once restarted
	err = h.install(context.Background(), reinstall, loginAccount, nil)
	if err == nil || errors.Is(err, service.ErrLifecycleRollbackIncomplete) {
		t.Fatalf("a reinstall whose undo finished = %v, want a failure that is not an unfinished restore", err)
	}
}
