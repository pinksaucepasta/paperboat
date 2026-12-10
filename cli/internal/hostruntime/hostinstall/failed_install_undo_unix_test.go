//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Main 15fc66e584 TestASlowRollbackIsWaitedForNotCutOff (hostruntimecmd/install_running_inventory_unix_test.go:320):
// a rollback must never be cut off by the caller's deadline or cancel. On the one-service tip the undo of a failed or
// cancelled install runs in the root step itself, under its own bound (paperboatd_unix.go:290, WithoutCancel); this
// is that guard. The install's context ends while it waits for readiness; the undo then still stops the unit and
// removes every file the install created, each service-manager call under a live context.
func TestAnInstallCancelledMidwayStillUndoesItselfUnderALiveContext(t *testing.T) {
	h, commands := testHost(t, "linux")
	ctx, cancel := context.WithCancel(t.Context())
	h.ready = func(context.Context) error {
		cancel() // the caller gives up while the service starts
		return errors.New("host child not ready")
	}
	var cutOff []string
	run := h.run
	h.run = func(callCtx context.Context, name string, args ...string) error {
		if callCtx.Err() != nil {
			cutOff = append(cutOff, strings.Join(append([]string{name}, args...), " "))
		}
		return run(callCtx, name, args...)
	}
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	err := h.install(ctx, request, loginAccount, nil)
	if err == nil {
		t.Fatal("a cancelled install succeeded")
	}
	if len(cutOff) != 0 {
		t.Fatalf("the undo ran service-manager calls under the cancelled caller's context: %q", cutOff)
	}
	if joined := strings.Join(*commands, "|"); !strings.Contains(joined, "systemctl stop paperboatd.service") {
		t.Fatalf("the undo did not stop the unit: %q", *commands)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile(), statedir.Base()} {
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s left behind after a cancelled first install: %v", path, statErr)
		}
	}
}
