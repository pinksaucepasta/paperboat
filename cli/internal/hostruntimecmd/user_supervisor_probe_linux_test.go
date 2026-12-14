package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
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

// pb pair beside a supervisor started by hand (pb daemon start) or by an entrypoint: it has no unit the probe reads, so
// pair waited 60 s and failed. Pair now has that supervisor restart its host on the new enrollment.
func TestPairBesideUnitlessSupervisorRestartsItsHost(t *testing.T) {
	// PAPERBOAT_USER_MODE unset (docker exec), and set as our image and a Paperboat terminal set it
	for _, declared := range []bool{false, true} {
		t.Run(fmt.Sprintf("declared=%v", declared), func(t *testing.T) { testPairBesideUnitlessSupervisor(t, declared) })
	}
}

func testPairBesideUnitlessSupervisor(t *testing.T, declared bool) {
	oldRunning, oldAdmin := foregroundRunning, adminCall
	t.Cleanup(func() { foregroundRunning, adminCall = oldRunning, oldAdmin })
	t.Setenv(usermode.Env, "1")
	if !declared {
		if err := os.Unsetenv(usermode.Env); err != nil {
			t.Fatal(err)
		}
	}
	foregroundRunning = func() bool { return true }
	stateRoot := t.TempDir()
	var ops []string
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		ops = append(ops, string(request.Op))
		if request.Op == adminapi.OpStatus {
			writeServerHeartbeat(t, stateRoot, 1)
			result, _ := json.Marshal(adminapi.Status{HostReady: true})
			return adminapi.Response{OK: true, Result: result}, nil
		}
		return adminapi.Response{OK: true}, nil
	}
	if err := startUserDaemonWithoutSystemd(t.Context(), io.Discard, stateRoot); err != nil {
		t.Fatal(err)
	}
	if len(ops) == 0 || ops[0] != string(adminapi.OpRestartHost) {
		t.Fatalf("admin ops = %v, want the running supervisor's host restarted first", ops)
	}
}

// In user mode pb install put pb in ~/.local/bin, so a non-root uninstall removes that one (2026-12-14).
func TestForegroundBinaryLeftIsTheUserModePb(t *testing.T) {
	oldRoot, oldNoSystemd := foregroundPurgeAsRoot, NoSystemd
	t.Cleanup(func() { foregroundPurgeAsRoot, NoSystemd = oldRoot, oldNoSystemd })
	foregroundPurgeAsRoot = func() bool { return false }
	NoSystemd = func() bool { return true }
	if os.Geteuid() == 0 {
		t.Skip("user mode is never on for root")
	}
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv(usermode.Env, "1")
	path := filepath.Join(home, ".local", "bin", "pb")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("pb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := ForegroundBinaryLeft(); got != path {
		t.Fatalf("ForegroundBinaryLeft() = %q, want the account's %q", got, path)
	}
}

// A pair that started Paperboat in a container says how to keep it running across restarts: the container's main
// command is `pb daemon --foreground` (2fcfb328f2; nothing started inside a container outlives it).
func TestNoSystemdPairNamesTheContainerMainCommand(t *testing.T) {
	for _, want := range []string{"no systemd", "container", "`pb daemon --foreground`", "main command"} {
		if !strings.Contains(noSystemdStartedMessage, want) {
			t.Fatalf("message %q lacks %q", noSystemdStartedMessage, want)
		}
	}
}
