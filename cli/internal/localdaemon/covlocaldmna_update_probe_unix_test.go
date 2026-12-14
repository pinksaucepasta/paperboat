//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// covLocalDmnAFakeController records every lifecycle call in order.
type covLocalDmnAFakeController struct {
	status     service.NativeControllerStatus
	inspectErr error
	stopErr    error
	startErr   error
	calls      []string
}

var _ service.NativeLifecycleController = (*covLocalDmnAFakeController)(nil)

func (c *covLocalDmnAFakeController) Apply(context.Context, string, bool) error {
	c.calls = append(c.calls, "apply")
	return nil
}

func (c *covLocalDmnAFakeController) Remove(context.Context, string) error {
	c.calls = append(c.calls, "remove")
	return nil
}

func (c *covLocalDmnAFakeController) Inspect(_ context.Context, path string) (service.NativeControllerStatus, error) {
	c.calls = append(c.calls, "inspect:"+path)
	return c.status, c.inspectErr
}

func (c *covLocalDmnAFakeController) Enable(_ context.Context, path string) error {
	c.calls = append(c.calls, "enable:"+path)
	return nil
}

func (c *covLocalDmnAFakeController) Disable(_ context.Context, path string) error {
	c.calls = append(c.calls, "disable:"+path)
	return nil
}

func (c *covLocalDmnAFakeController) Start(_ context.Context, path string) error {
	c.calls = append(c.calls, "start:"+path)
	return c.startErr
}

func (c *covLocalDmnAFakeController) Stop(_ context.Context, path string) error {
	c.calls = append(c.calls, "stop:"+path)
	return c.stopErr
}

func (c *covLocalDmnAFakeController) covLocalDmnAInspectCalls() int {
	n := 0
	for _, call := range c.calls {
		if strings.HasPrefix(call, "inspect:") {
			n++
		}
	}
	return n
}

// covLocalDmnAFixture drives the update-probe seams with recorded fakes.
type covLocalDmnAFixture struct {
	controller *covLocalDmnAFakeController
	home       string
	root       string
	homeErr    error
	env        map[string]string
	envErr     error
	envCalls   int
	envHome    string
	envPlat    string

	snapshot          localapi.Snapshot
	snapshotErr       error
	snapshotCalls     int
	snapshotClientNil bool
	snapshotDeadline  bool

	euid          int
	containerRoot string
	pids          []int
	pidCalls      int
	killCalls     int
	killPID       int
	killSig       syscall.Signal
	killErr       error
}

func covLocalDmnANewFixture(t *testing.T) *covLocalDmnAFixture {
	t.Helper()
	home := shorttemp.Dir(t)
	root := filepath.Join(home, "root")
	return &covLocalDmnAFixture{
		controller: &covLocalDmnAFakeController{},
		home:       home,
		root:       root,
		env:        map[string]string{"HOME": home, "PAPERBOAT_RUNTIME_STATE_ROOT": root},
		euid:       os.Geteuid(),
		pids:       []int{41, 52},
	}
}

func (f *covLocalDmnAFixture) covLocalDmnAInstall(t *testing.T) {
	t.Helper()
	oldController, oldHome, oldEnv := updateController, updateHomeDir, updateServiceEnv
	oldSnapshot, oldPID, oldKill := updateDaemonSnapshot, updateDaemonPID, updateKillDaemon
	oldEUID, oldContainerRoot := updateEUID, updateContainerRoot
	updateController = func() service.NativeLifecycleController { return f.controller }
	updateHomeDir = func() (string, error) { return f.home, f.homeErr }
	updateServiceEnv = func(platform, home string) (map[string]string, error) {
		f.envCalls++
		f.envPlat, f.envHome = platform, home
		if f.envErr != nil {
			return nil, f.envErr
		}
		return f.env, nil
	}
	updateDaemonSnapshot = func(ctx context.Context, client *localapi.Client) (localapi.Snapshot, error) {
		f.snapshotCalls++
		f.snapshotClientNil = client == nil
		_, f.snapshotDeadline = ctx.Deadline()
		return f.snapshot, f.snapshotErr
	}
	updateDaemonPID = func(context.Context) (int, error) {
		f.pidCalls++
		pid := f.pids[0]
		if len(f.pids) > 1 {
			f.pids = f.pids[1:]
		}
		return pid, nil
	}
	updateKillDaemon = func(pid int, sig syscall.Signal) error {
		f.killCalls++
		f.killPID, f.killSig = pid, sig
		return f.killErr
	}
	updateEUID = func() int { return f.euid }
	updateContainerRoot = func(string) string { return f.containerRoot }
	t.Cleanup(func() {
		updateController, updateHomeDir, updateServiceEnv = oldController, oldHome, oldEnv
		updateDaemonSnapshot, updateDaemonPID, updateKillDaemon = oldSnapshot, oldPID, oldKill
		updateEUID, updateContainerRoot = oldEUID, oldContainerRoot
	})
}

func covLocalDmnADefinitionPath(t *testing.T, f *covLocalDmnAFixture) string {
	t.Helper()
	switch runtime.GOOS {
	case "linux":
		if f.containerRoot != "" {
			return ContainerSupervisorPath(f.containerRoot, os.Getenv("XDG_STATE_HOME"))
		}
		return "/etc/systemd/system/paperboatd.service"
	case "darwin":
		return "/Library/LaunchDaemons/" + service.DaemonLabel + ".plist"
	default:
		t.Fatalf("unexpected GOOS %q", runtime.GOOS)
		return ""
	}
}

func TestCovLocalDmnAProbeCurrentUserForUpdateNotInstalled(t *testing.T) {
	f := covLocalDmnANewFixture(t)
	f.envErr = fmt.Errorf("open declaration: %w", os.ErrNotExist)
	f.covLocalDmnAInstall(t)

	got, err := ProbeCurrentUserForUpdate(context.Background())
	if err != nil {
		t.Fatalf("not installed probe error = %v, want nil", err)
	}
	if got.Schema != UpdateProbeSchema || got.Enabled || got.Running || got.Version != "" || got.Machines != 0 || len(got.Health) != 0 {
		t.Fatalf("not installed probe = %+v", got)
	}
	if f.envCalls != 1 || f.envHome != f.home || f.envPlat != runtime.GOOS {
		t.Fatalf("env seam calls=%d home=%q platform=%q", f.envCalls, f.envHome, f.envPlat)
	}
	if len(f.controller.calls) != 0 || f.snapshotCalls != 0 {
		t.Fatalf("controller=%v snapshotCalls=%d, want neither called", f.controller.calls, f.snapshotCalls)
	}
}

func TestCovLocalDmnAProbeCurrentUserForUpdateInspectError(t *testing.T) {
	f := covLocalDmnANewFixture(t)
	sentinel := errors.New("inspect boom")
	f.controller.status = service.NativeControllerStatus{Enabled: true}
	f.controller.inspectErr = sentinel
	f.covLocalDmnAInstall(t)

	got, err := ProbeCurrentUserForUpdate(context.Background())
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "daemon service status") {
		t.Fatalf("probe error = %v, want wrapped inspect sentinel", err)
	}
	if got.Schema != UpdateProbeSchema || !got.Enabled || got.Running {
		t.Fatalf("probe on inspect error = %+v, want schema+Enabled only", got)
	}
	if f.snapshotCalls != 0 {
		t.Fatalf("snapshot called %d times after inspect error", f.snapshotCalls)
	}
	if !slices.Equal(f.controller.calls, []string{"inspect:"}) {
		t.Fatalf("controller calls = %v", f.controller.calls)
	}
}

func TestCovLocalDmnAProbeCurrentUserForUpdateSnapshotError(t *testing.T) {
	f := covLocalDmnANewFixture(t)
	sentinel := errors.New("snapshot boom")
	f.controller.status = service.NativeControllerStatus{Enabled: true, Running: true}
	f.snapshotErr = sentinel
	f.covLocalDmnAInstall(t)

	got, err := ProbeCurrentUserForUpdate(context.Background())
	if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "daemon snapshot") {
		t.Fatalf("probe error = %v, want wrapped snapshot sentinel", err)
	}
	if got.Schema != UpdateProbeSchema || !got.Enabled || got.Running || got.Version != "" {
		t.Fatalf("probe on snapshot error = %+v", got)
	}
	if f.snapshotCalls != 1 || f.snapshotClientNil || !f.snapshotDeadline {
		t.Fatalf("snapshot calls=%d clientNil=%v deadline=%v", f.snapshotCalls, f.snapshotClientNil, f.snapshotDeadline)
	}
}

func TestCovLocalDmnAProbeCurrentUserForUpdateMapsSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name         string
		snapshot     localapi.Snapshot
		wantOffline  bool
		wantHealth   []string
		wantTitles   []string
		wantMachines uint32
	}{
		{
			name: "offline only",
			snapshot: localapi.Snapshot{
				DaemonVersion: "v9.9", DaemonState: "degraded",
				Machines: []localapi.MachineStatus{{ID: "m1"}, {ID: "m2"}},
				Health:   []localapi.HealthItem{{Code: "control_plane_unavailable", Title: "server unreachable"}},
			},
			wantOffline: true, wantHealth: []string{"control_plane_unavailable"}, wantTitles: []string{"server unreachable"}, wantMachines: 2,
		},
		{
			name: "multiple health items keep order",
			snapshot: localapi.Snapshot{
				DaemonVersion: "v1.0", DaemonState: "ready",
				Machines: []localapi.MachineStatus{{ID: "m1"}},
				Health:   []localapi.HealthItem{{Code: "a_code", Title: "A title"}, {Code: "control_plane_unavailable", Title: "B title"}},
			},
			wantOffline: false, wantHealth: []string{"a_code", "control_plane_unavailable"}, wantTitles: []string{"A title", "B title"}, wantMachines: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := covLocalDmnANewFixture(t)
			f.controller.status = service.NativeControllerStatus{Enabled: true, Running: true}
			f.snapshot = tc.snapshot
			f.covLocalDmnAInstall(t)

			got, err := ProbeCurrentUserForUpdate(context.Background())
			if err != nil {
				t.Fatalf("probe error = %v", err)
			}
			if got.Schema != UpdateProbeSchema || !got.Enabled || !got.Running {
				t.Fatalf("probe = %+v, want schema+Enabled+Running", got)
			}
			if got.Version != tc.snapshot.DaemonVersion || got.State != tc.snapshot.DaemonState {
				t.Fatalf("version/state = %q/%q, want %q/%q", got.Version, got.State, tc.snapshot.DaemonVersion, tc.snapshot.DaemonState)
			}
			if got.Machines != tc.wantMachines || got.ControlPlaneUnavailableOnly != tc.wantOffline {
				t.Fatalf("machines=%d offlineOnly=%v, want %d/%v", got.Machines, got.ControlPlaneUnavailableOnly, tc.wantMachines, tc.wantOffline)
			}
			if !slices.Equal(got.Health, tc.wantHealth) || !slices.Equal(got.HealthTitles, tc.wantTitles) {
				t.Fatalf("health=%v titles=%v, want %v/%v", got.Health, got.HealthTitles, tc.wantHealth, tc.wantTitles)
			}
			if f.snapshotCalls != 1 || f.snapshotClientNil || !f.snapshotDeadline {
				t.Fatalf("snapshot calls=%d clientNil=%v deadline=%v", f.snapshotCalls, f.snapshotClientNil, f.snapshotDeadline)
			}
		})
	}
}

func TestCovLocalDmnACurrentUserDaemonStates(t *testing.T) {
	inspectSentinel := errors.New("inspect boom")
	envSentinel := errors.New("env boom")
	homeSentinel := errors.New("home boom")
	enabled := service.NativeControllerStatus{Enabled: true, Registered: true}
	running := service.NativeControllerStatus{Enabled: true, Registered: true, Running: true, Ready: true}
	for _, tc := range []struct {
		name         string
		setup        func(f *covLocalDmnAFixture)
		wantClient   bool
		wantStatus   service.NativeControllerStatus
		wantErr      error
		wantErrText  string
		wantInspect  int
		wantEnvCalls int
	}{
		{
			name:         "home error",
			setup:        func(f *covLocalDmnAFixture) { f.homeErr = homeSentinel },
			wantErr:      homeSentinel,
			wantEnvCalls: 0,
		},
		{
			name:         "missing declaration",
			setup:        func(f *covLocalDmnAFixture) { f.envErr = fmt.Errorf("open: %w", os.ErrNotExist) },
			wantEnvCalls: 1,
		},
		{
			name:         "env error",
			setup:        func(f *covLocalDmnAFixture) { f.envErr = envSentinel },
			wantErr:      envSentinel,
			wantEnvCalls: 1,
		},
		{
			name: "inspect error keeps status",
			setup: func(f *covLocalDmnAFixture) {
				f.controller.status = enabled
				f.controller.inspectErr = inspectSentinel
			},
			wantStatus: enabled, wantErr: inspectSentinel, wantErrText: "daemon service status", wantInspect: 1, wantEnvCalls: 1,
		},
		{
			name:         "not running",
			setup:        func(f *covLocalDmnAFixture) { f.controller.status = enabled },
			wantStatus:   enabled,
			wantInspect:  1,
			wantEnvCalls: 1,
		},
		{
			name: "running returns client at declared root",
			setup: func(f *covLocalDmnAFixture) {
				f.controller.status = running
			},
			wantClient: true, wantStatus: running, wantInspect: 1, wantEnvCalls: 1,
		},
		{
			name: "oversize socket env refused with status",
			setup: func(f *covLocalDmnAFixture) {
				f.controller.status = running
				f.euid = 1000 // root ignores the override (TestCovLocalDmnAProbeRootIgnoresDeclaredRoot)
				f.env = map[string]string{"HOME": f.home, "PAPERBOAT_RUNTIME_STATE_ROOT": "/" + strings.Repeat("a", 180)}
			},
			wantStatus: running, wantErr: localapi.ErrInvalidConfig, wantInspect: 1, wantEnvCalls: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := covLocalDmnANewFixture(t)
			tc.setup(f)
			f.covLocalDmnAInstall(t)

			client, status, err := currentUserDaemon(context.Background())
			if tc.wantErr == nil && err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			if tc.wantErr != nil && (!errors.Is(err, tc.wantErr) || (tc.wantErrText != "" && !strings.Contains(err.Error(), tc.wantErrText))) {
				t.Fatalf("error = %v, want %v containing %q", err, tc.wantErr, tc.wantErrText)
			}
			if tc.wantClient != (client != nil) {
				t.Fatalf("client nil=%v, want client=%v (err=%v)", client == nil, tc.wantClient, err)
			}
			if status != tc.wantStatus {
				t.Fatalf("status = %+v, want %+v", status, tc.wantStatus)
			}
			if got := f.controller.covLocalDmnAInspectCalls(); got != tc.wantInspect {
				t.Fatalf("inspect calls = %d, want %d (calls=%v)", got, tc.wantInspect, f.controller.calls)
			}
			if f.envCalls != tc.wantEnvCalls {
				t.Fatalf("env calls = %d, want %d", f.envCalls, tc.wantEnvCalls)
			}
			if tc.name == "running returns client at declared root" && os.Geteuid() != 0 {
				info, statErr := os.Stat(filepath.Join(f.root, "daemon"))
				if statErr != nil || !info.IsDir() {
					t.Fatalf("declared state root not created under %q: %v", f.root, statErr)
				}
			}
		})
	}
}

// A root daemon resolves its socket through statedir.UserOverride, which ignores PAPERBOAT_RUNTIME_STATE_ROOT; the
// probe applied the unit's value and dialed <root>/run/pb.sock, which no daemon serves (container pair, 2026-12-14).
func TestCovLocalDmnAProbeRootIgnoresDeclaredRoot(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "") // a shipped pb: the test root would keep the override honored
	f := covLocalDmnANewFixture(t)
	f.euid = 0
	f.controller.status = service.NativeControllerStatus{Enabled: true, Running: true}
	f.env = map[string]string{"HOME": f.home, "PAPERBOAT_RUNTIME_STATE_ROOT": "/" + strings.Repeat("a", 180)}
	f.covLocalDmnAInstall(t)
	if _, _, err := currentUserDaemon(context.Background()); errors.Is(err, localapi.ErrInvalidConfig) {
		t.Fatalf("root probe used the unit's PAPERBOAT_RUNTIME_STATE_ROOT: %v", err)
	}
}

func TestCovLocalDmnARestartCurrentUserForUpdate(t *testing.T) {
	envSentinel := errors.New("env boom")
	stopSentinel := errors.New("stop boom")
	startSentinel := errors.New("start boom")
	notRunning := service.NativeControllerStatus{Enabled: true}
	for _, tc := range []struct {
		name    string
		setup   func(f *covLocalDmnAFixture)
		wantErr error
		check   func(t *testing.T, f *covLocalDmnAFixture)
	}{
		{
			name: "missing declaration refuses before any restart",
			setup: func(f *covLocalDmnAFixture) {
				f.envErr = fmt.Errorf("open: %w", os.ErrNotExist)
			},
			wantErr: os.ErrNotExist,
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				if f.envCalls != 1 || f.envHome != f.home {
					t.Fatalf("env calls=%d home=%q, want the single gate read of the fake home", f.envCalls, f.envHome)
				}
				if len(f.controller.calls) != 0 || f.killCalls != 0 || f.pidCalls != 0 {
					t.Fatalf("restart side effects happened: controller=%v kill=%d pid=%d", f.controller.calls, f.killCalls, f.pidCalls)
				}
			},
		},
		{
			name: "env error refuses before any restart",
			setup: func(f *covLocalDmnAFixture) {
				f.envErr = envSentinel
			},
			wantErr: envSentinel,
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				if len(f.controller.calls) != 0 || f.killCalls != 0 || f.pidCalls != 0 {
					t.Fatalf("restart side effects happened: controller=%v kill=%d pid=%d", f.controller.calls, f.killCalls, f.pidCalls)
				}
			},
		},
		{
			name: "non-root own daemon gets SIGTERM only",
			setup: func(f *covLocalDmnAFixture) {
				f.euid, f.containerRoot = 1000, ""
				f.controller.status = notRunning
			},
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				if f.killCalls != 1 || f.killPID != 41 || f.killSig != syscall.SIGTERM {
					t.Fatalf("kill calls=%d pid=%d sig=%v, want one SIGTERM to 41", f.killCalls, f.killPID, f.killSig)
				}
				if f.pidCalls != 2 {
					t.Fatalf("pid calls = %d, want previous + restarted", f.pidCalls)
				}
				if !slices.Equal(f.controller.calls, []string{"inspect:"}) {
					t.Fatalf("controller calls = %v, want only the vault inspect before restart", f.controller.calls)
				}
			},
		},
		{
			name: "non-root container uses controller stop then start",
			setup: func(f *covLocalDmnAFixture) {
				f.euid, f.containerRoot = 1000, "/container-home"
				f.controller.status = notRunning
			},
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				want := []string{"inspect:", "stop:", "start:" + covLocalDmnADefinitionPath(t, f)}
				if !slices.Equal(f.controller.calls, want) {
					t.Fatalf("controller calls = %v, want %v", f.controller.calls, want)
				}
				if f.killCalls != 0 || f.pidCalls != 0 {
					t.Fatalf("own-daemon kill path taken: kill=%d pid=%d", f.killCalls, f.pidCalls)
				}
			},
		},
		{
			name: "root stop error prevents start",
			setup: func(f *covLocalDmnAFixture) {
				f.euid = 0
				f.controller.status = notRunning
				f.controller.stopErr = stopSentinel
			},
			wantErr: stopSentinel,
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				if !slices.Equal(f.controller.calls, []string{"inspect:", "stop:"}) {
					t.Fatalf("controller calls = %v, want inspect+stop with no start", f.controller.calls)
				}
				if f.killCalls != 0 {
					t.Fatalf("kill calls = %d, want 0 on controller path", f.killCalls)
				}
			},
		},
		{
			name: "root start error is returned after stop",
			setup: func(f *covLocalDmnAFixture) {
				f.euid = 0
				f.controller.status = notRunning
				f.controller.startErr = startSentinel
			},
			wantErr: startSentinel,
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				want := []string{"inspect:", "stop:", "start:" + covLocalDmnADefinitionPath(t, f)}
				if !slices.Equal(f.controller.calls, want) {
					t.Fatalf("controller calls = %v, want %v", f.controller.calls, want)
				}
			},
		},
		{
			name: "root stop then start at definition path",
			setup: func(f *covLocalDmnAFixture) {
				f.euid = 0
				f.controller.status = notRunning
			},
			check: func(t *testing.T, f *covLocalDmnAFixture) {
				t.Helper()
				want := []string{"inspect:", "stop:", "start:" + covLocalDmnADefinitionPath(t, f)}
				if !slices.Equal(f.controller.calls, want) {
					t.Fatalf("controller calls = %v, want %v", f.controller.calls, want)
				}
				if f.killCalls != 0 || f.pidCalls != 0 {
					t.Fatalf("own-daemon kill path taken: kill=%d pid=%d", f.killCalls, f.pidCalls)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := covLocalDmnANewFixture(t)
			tc.setup(f)
			f.covLocalDmnAInstall(t)

			err := RestartCurrentUserForUpdate(context.Background())
			if tc.wantErr == nil && err != nil {
				t.Fatalf("restart error = %v, want nil", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("restart error = %v, want %v", err, tc.wantErr)
			}
			tc.check(t, f)
		})
	}
}
