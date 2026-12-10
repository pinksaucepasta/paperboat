//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// Main 15fc66e584 TestASecondInstallSaysAnotherInstallIsRunning (hostruntimecmd/install_slow_step_unix_test.go:128),
// root side. Two root installs, or an install and an uninstall (or paperboatd's updater), both replaced pb, the
// install record and the unit. While another holds the install lock (testHost's state root: the lock sits beside its
// run directory), install and uninstall refuse with installlock.ErrBusy and change nothing; each releases the lock
// when it ends. Mutation that fails it: removing installlock.Try from unixHost.install or unixHost.uninstall.
func TestASecondInstallOrUninstallRefusesWhileAnotherRuns(t *testing.T) {
	t.Setenv(usermode.Env, "") // a root install: user mode has no root install or updater to race
	h, commands := testHost(t, "linux")
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	release, err := installlock.Try()
	if err != nil {
		t.Fatal(err)
	}
	if err := h.install(context.Background(), request, loginAccount, nil); err != installlock.ErrBusy {
		t.Fatalf("install while another holds the lock = %v, want installlock.ErrBusy", err)
	}
	if _, err := os.Lstat(h.binary); !errors.Is(err, os.ErrNotExist) || len(*commands) != 0 {
		t.Fatalf("a refused install changed the machine: %v, commands %q", err, *commands)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}

	if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
		t.Fatalf("install once the lock is free: %v", err)
	}
	if release, err = installlock.Try(); err != nil {
		t.Fatalf("install did not release the lock: %v", err)
	}
	*commands = nil
	if err := h.uninstall(context.Background()); err != installlock.ErrBusy {
		t.Fatalf("uninstall while another holds the lock = %v, want installlock.ErrBusy", err)
	}
	if _, err := os.Lstat(statedir.InstallFile()); err != nil || len(*commands) != 0 {
		t.Fatalf("a refused uninstall changed the machine: %v, commands %q", err, *commands)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall once the lock is free: %v", err)
	}
	if release, err = installlock.Try(); err != nil {
		t.Fatalf("uninstall did not release the lock: %v", err)
	}
	_ = release()
}
