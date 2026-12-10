//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Restored from main (purge_nosystemd_unix_test.go). golden G-07 root container (no systemd as PID 1, no
// systemctl): root uninstall failed on systemctl (errno 2) and kept the whole installation. Without systemd there is
// no unit, so uninstall runs no service manager command at all and removes the installation.
func TestPurgeWithoutSystemdSkipsSystemctl(t *testing.T) {
	h, _ := testHost(t, "linux")
	h.managedUnit = false
	installed(t, h)
	// A container's install (installBinaryOnly) writes no unit.
	if err := os.Remove(h.unitPath); err != nil {
		t.Fatal(err)
	}
	var commands []string
	h.run = func(_ context.Context, name string, args ...string) error {
		commands = append(commands, strings.Join(append([]string{name}, args...), " "))
		return &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	if err := h.uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall without systemd: %v", err)
	}
	if len(commands) != 0 {
		t.Fatalf("uninstall without systemd ran %q", commands)
	}
	for _, path := range []string{h.binary, statedir.Base(), statedir.RunDir()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s survived the uninstall: %v", path, err)
		}
	}
}
