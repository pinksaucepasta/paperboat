//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

// A cancelled install starts no privileged child; one that starts runs under suppliedInstallBound.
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
