//go:build !windows

package main

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// golden G-07: a user-mode install (a container run with --user, no system service) whose paperboatd is not running
// asked for sudo to uninstall, which a stock container does not have. User mode removes the user's own install
// without sudo; an ordinary account outside user mode is still escalated.
func TestUninstallOfAUserModeInstallWithTheServiceDownNeedsNoSudo(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("user mode is off for root")
	}
	originalDo, originalAdmin, originalRequire := adminDo, processIsAdmin, requireAdmin
	t.Cleanup(func() { adminDo, processIsAdmin, requireAdmin = originalDo, originalAdmin, originalRequire })
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, adminapi.ErrUnavailable
	}
	processIsAdmin = func() bool { return false }
	escalated := 0
	asked := errors.New("asked for sudo")
	requireAdmin = func(context.Context) error { escalated++; return asked }
	t.Setenv("PATH", t.TempDir()) // no sudo anywhere

	t.Setenv(usermode.Env, "1")
	if err := stopServiceForUninstall(t.Context()); err != nil || escalated != 0 {
		t.Fatalf("user mode: err %v, escalations %d; want the uninstall to go on without sudo", err, escalated)
	}

	t.Setenv(usermode.Env, "")
	if err := stopServiceForUninstall(t.Context()); !errors.Is(err, asked) || escalated != 1 {
		t.Fatalf("an ordinary account outside user mode: err %v, escalations %d; want one sudo escalation", err, escalated)
	}
}
