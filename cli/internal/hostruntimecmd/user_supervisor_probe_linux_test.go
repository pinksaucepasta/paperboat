package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// Pair on a host without systemd waits on ProbeCurrentUserForUpdate for the supervisor it started. The probe looked
// for a unit nothing writes there, so it saw no daemon and pair failed after 60 s on a working machine (ubuntu:24.04
// container, 2026-12-14). The probe must read the unit pair wrote and find its live process.
func TestUpdateProbeFindsDetachedSupervisor(t *testing.T) {
	oldSystemd := service.SystemdAvailable
	t.Cleanup(func() { service.SystemdAvailable = oldSystemd })
	service.SystemdAvailable = func() bool { return false }
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", "")
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		t.Fatal(err)
	}
	// The detached controller refuses a group-writable binary, as it would the installed pb.
	if info, err := os.Stat(executable); err != nil || os.Chmod(executable, info.Mode().Perm()&^0o022) != nil {
		t.Fatalf("stat/chmod test binary: %v", err)
	}
	path, err := userSupervisorDefinition(os.Getenv, executable, "https://api.example.test", filepath.Join(home, "state"))
	if err != nil {
		t.Fatal(err)
	}
	// The pid file names this test process, whose executable is the unit's ExecStart: a live supervisor.
	if err := os.WriteFile(path+".pid", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	probe, err := localdaemon.ProbeCurrentUserForUpdate(context.Background())
	// No local API answers here, so the probe fails reaching it; before the fix it stopped earlier with no error.
	if err == nil && !probe.Running {
		t.Fatalf("probe did not see the running supervisor: %+v", probe)
	}
	if !probe.Enabled {
		t.Fatalf("probe did not find the supervisor's unit: %+v", probe)
	}
}
