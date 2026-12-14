package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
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
	info, err := os.Stat(executable)
	if err == nil {
		err = os.Chmod(executable, info.Mode().Perm()&^0o022)
	}
	if err != nil {
		t.Fatalf("make the test binary not group-writable: %v", err)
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
	if !errors.Is(err, localapi.ErrTransportUnavailable) || !probe.Enabled {
		t.Fatalf("probe did not reach the running supervisor: %+v, err %v", probe, err)
	}
	// pb login restarts the daemon only when this sees it installed (auth_daemon_restart_unix.go).
	state, err := localdaemon.InspectSystemService(context.Background(), executable)
	if err != nil || !state.Installed || !state.Running {
		t.Fatalf("service state %+v, err %v: want the supervisor installed and running", state, err)
	}
}
