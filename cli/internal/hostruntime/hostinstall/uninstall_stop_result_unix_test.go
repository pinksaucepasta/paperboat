//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A failed --stop does not fail an uninstall whose process sweep ends the processes; when the sweep cannot, both say why.
func TestUninstallJudgesTheStopByTheProcessSweep(t *testing.T) {
	for _, refused := range []bool{false, true} {
		h, _ := testHost(t, "linux")
		installed(t, h)
		h.stopSessions = func(context.Context, statedir.Install) error { return errors.New("--stop timed out") }
		h.stopWait = 200 * time.Millisecond
		alive := true
		h.processes = func(context.Context, string, int) ([]int, error) {
			if alive {
				return []int{4242}, nil
			}
			return nil, nil
		}
		h.signal = func(_ int, signal syscall.Signal) error {
			if refused && signal == syscall.SIGKILL {
				return syscall.EPERM
			}
			alive = refused
			return nil
		}
		err := h.uninstall(context.Background())
		if !refused && err != nil {
			t.Fatalf("the sweep ended it: uninstall = %v, want nil", err)
		}
		if refused && (err == nil || !strings.Contains(err.Error(), "4242") || !strings.Contains(err.Error(), "restart this computer") ||
			!strings.Contains(err.Error(), "--stop timed out")) {
			t.Fatalf("the sweep could not: uninstall = %v", err)
		}
	}
}
