//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

// Main 15fc66e584 TestFailedInstallInventoryIsBoundedAndCancelledInstallStartsNone
// (install_running_inventory_unix_test.go:30). CI 42029070896: a cancelled pb install still started a privileged
// child under context.WithoutCancel, with no deadline, and the workspace test hung for 30 minutes. A cancelled install
// starts no privileged child (install_unix.go:61); the one that does start runs under suppliedInstallBound
// (install_unix.go:130). Adapted: the tip has no inventory step, so the bound is checked on the install step itself.
func TestFailedInstallInventoryIsBoundedAndCancelledInstallStartsNone(t *testing.T) {
	executable, source, server := privilegedStepFixture(t)
	original := privilegedInstallCommand
	t.Cleanup(func() { privilegedInstallCommand = original })
	type started struct {
		operation string
		bounded   bool
	}
	var children []started
	privilegedInstallCommand = func(ctx context.Context, _ int, _, _, _ string, arguments ...string) *exec.Cmd {
		deadline, bounded := ctx.Deadline()
		children = append(children, started{arguments[len(arguments)-1], bounded && time.Until(deadline) <= suppliedInstallBound})
		return exec.CommandContext(ctx, "/bin/false") // the privileged step fails
	}

	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("cancelled by the caller"))
	if _, err := installService(ctx, executable, source, server); err == nil {
		t.Fatal("cancelled install succeeded")
	}
	if len(children) != 0 {
		t.Fatalf("cancelled install started %+v; want no privileged child", children)
	}

	if _, err := installService(t.Context(), executable, source, server); err == nil {
		t.Fatal("failed install succeeded")
	}
	if len(children) != 1 || children[0].operation != "install" || !children[0].bounded {
		t.Fatalf("failed install started %+v, want one bounded install step", children)
	}
}
