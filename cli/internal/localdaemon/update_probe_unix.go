//go:build darwin || linux

package localdaemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/unit"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"howett.net/plist"
)

const UpdateProbeSchema = "paperboat.update-probe/v1"

// updateProbeStepTimeout bounds each step of the updater's daemon probe (the service manager's status, the daemon's
// snapshot) and names the step that did not answer, so a stuck probe says where it hung (issue #141).
const updateProbeStepTimeout = 4 * time.Second

// UpdateProbe is the minimum authenticated daemon observation needed by the
// privileged updater. Machine identities and user content never cross this IPC.
type UpdateProbe struct {
	Schema                      string `json:"schema"`
	Version                     string `json:"version"`
	State                       string `json:"state"`
	Machines                    uint32 `json:"machines"`
	ControlPlaneUnavailableOnly bool   `json:"control_plane_unavailable_only"`
	Running                     bool   `json:"running"`
	// Enabled is the daemon's service enablement (systemd UnitFileState enabled; launchd: registered). The automatic
	// updater acts only on an enabled, running, signed-in daemon (user decision 2026-12-07).
	Enabled bool `json:"enabled"`
	// Health is the codes of the daemon's health items, so a failed install names the step that failed.
	Health []string `json:"health,omitempty"`
	// HealthTitles are the same items' titles (they name the failing step, e.g. "the machine names step failed").
	HealthTitles []string `json:"health_titles,omitempty"`
}

// The update-probe seams below are replaced in tests, in the style of inspectSystemService and
// restartBoundDaemon in service_unix.go.
var (
	updateController     = updateDaemonController
	updateHomeDir        = os.UserHomeDir
	updateServiceEnv     = updateServiceEnvironment
	updateDaemonSnapshot = func(ctx context.Context, client *localapi.Client) (localapi.Snapshot, error) {
		return client.Snapshot(ctx)
	}
	updateDaemonPID     = daemonProcessID
	updateKillDaemon    = func(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }
	updateEUID          = os.Geteuid
	updateContainerRoot = containerRoot
)

// ProbeCurrentUserForUpdate runs as the enrolled user, preserving local API
// authorization. Read the installed declaration rather than inheriting the
// privileged updater's HOME, TMPDIR or XDG namespace.
func ProbeCurrentUserForUpdate(ctx context.Context) (UpdateProbe, error) {
	result := UpdateProbe{Schema: UpdateProbeSchema}
	client, status, err := currentUserDaemon(ctx)
	result.Enabled = status.Enabled
	// launchd reports any loaded job as enabled; `launchctl disable` alone is the owner's off switch too.
	if launchd, ok := updateController().(service.LaunchdController); ok && result.Enabled && launchd.Disabled(ctx) {
		result.Enabled = false
	}
	if err != nil || client == nil {
		return result, err
	}
	snapshotCtx, cancel := context.WithTimeout(ctx, updateProbeStepTimeout)
	defer cancel()
	snapshot, err := updateDaemonSnapshot(snapshotCtx, client)
	if err != nil {
		return result, fmt.Errorf("daemon snapshot: %w", err)
	}
	result.Version, result.State, result.Running = snapshot.DaemonVersion, snapshot.DaemonState, true
	result.Machines = uint32(len(snapshot.Machines))
	result.ControlPlaneUnavailableOnly = snapshot.OfflineOnly()
	for _, item := range snapshot.Health {
		result.Health = append(result.Health, item.Code)
		result.HealthTitles = append(result.HealthTitles, item.Title)
	}
	return result, nil
}

// servedEnvironment is the unit's environment as the child serving the local API sees it: paperboatd never passes it
// PAPERBOAT_RUNTIME_STATE_ROOT (hostruntimecmd childEnvironment), so the unit's value named a socket nothing serves
// (container pair, 2026-12-14). Test binaries keep it: their in-process daemons resolve it.
func servedEnvironment(environment map[string]string) func(string) string {
	return func(key string) string {
		if key == "PAPERBOAT_RUNTIME_STATE_ROOT" && localtestroot.Root() == "" {
			return ""
		}
		return environment[key]
	}
}

// currentUserDaemonClient returns a local API client for the enrolled user's daemon, or nil when it
// is not installed or not running.
func currentUserDaemonClient(ctx context.Context) (*localapi.Client, error) {
	client, _, err := currentUserDaemon(ctx)
	return client, err
}

// currentUserDaemon is currentUserDaemonClient with the daemon service's status.
func currentUserDaemon(ctx context.Context) (*localapi.Client, service.NativeControllerStatus, error) {
	home, err := updateHomeDir()
	if err != nil {
		return nil, service.NativeControllerStatus{}, err
	}
	environment, err := updateServiceEnv(runtime.GOOS, home)
	if errors.Is(err, os.ErrNotExist) {
		return nil, service.NativeControllerStatus{}, nil
	}
	if err != nil {
		return nil, service.NativeControllerStatus{}, err
	}
	inspectCtx, cancel := context.WithTimeout(ctx, updateProbeStepTimeout)
	status, err := updateController().Inspect(inspectCtx, "")
	cancel()
	if err != nil {
		return nil, status, fmt.Errorf("daemon service status: %w", err)
	}
	if !status.Running {
		return nil, status, nil
	}
	paths, err := localapi.ResolvePaths(servedEnvironment(environment), home, updateEUID())
	if err != nil {
		return nil, status, err
	}
	client, err := localapi.NewOwnerClient(paths.SocketPath, time.Second, updateEUID())
	return client, status, err
}

func RestartCurrentUserForUpdate(ctx context.Context) error {
	home, err := updateHomeDir()
	if err != nil {
		return err
	}
	if _, err := updateServiceEnv(runtime.GOOS, home); err != nil {
		return err
	}
	controller := updateController()
	return handOverVaultCustody(ctx, currentUserDaemonClient, func() error {
		// The operator cannot restart a system unit but owns the daemon's process.
		if updateEUID() != 0 && updateContainerRoot(home) == "" {
			return restartOwnDaemon(ctx, updateDaemonPID, func(pid int) error { return updateKillDaemon(pid, syscall.SIGTERM) }, 200*time.Millisecond)
		}
		if err := controller.Stop(ctx, ""); err != nil {
			return err
		}
		return controller.Start(ctx, updateServiceDefinitionPath(runtime.GOOS))
	})
}

// daemonRestartWindow bounds the wait for the service manager to start the daemon again (RestartSec is 1 s,
// launchd waits up to 10 s).
const daemonRestartWindow = 45 * time.Second

// restartOwnDaemon ends the running daemon and waits for the service manager, which restarts it always, to run
// a new process. A daemon that is not running cannot be started by this account.
func restartOwnDaemon(ctx context.Context, processID func(context.Context) (int, error), terminate func(int) error, poll time.Duration) error {
	previous, err := processID(ctx)
	if err != nil {
		return err
	}
	if previous > 1 {
		if err := terminate(previous); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
	}
	waitCtx, cancel := context.WithTimeout(ctx, daemonRestartWindow)
	defer cancel()
	for {
		current, err := processID(waitCtx)
		if err == nil && current > 1 && current != previous {
			return nil
		}
		select {
		case <-waitCtx.Done():
			return errors.Join(errors.New("the Paperboat local daemon did not start again; run sudo pb service start"), err, waitCtx.Err())
		case <-time.After(poll):
		}
	}
}

// daemonProcessID is the daemon service's running process, 0 when it has none.
func daemonProcessID(ctx context.Context) (int, error) {
	runner := service.ExecRunner{}
	if runtime.GOOS == "darwin" {
		output, err := runner.Output(ctx, "launchctl", "print", "system/"+service.DaemonLabel)
		if err != nil {
			return 0, err
		}
		return launchdProcessID(output), nil
	}
	output, err := runner.Output(ctx, "systemctl", "show", "--property=MainPID", "--value", "paperboatd.service")
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(output))
}

// launchdProcessID reads the job's own "pid = N" line (one tab deep) from launchctl print.
func launchdProcessID(output string) int {
	for _, line := range strings.Split(output, "\n") {
		if value, ok := strings.CutPrefix(line, "\tpid = "); ok {
			pid, _ := strconv.Atoi(strings.TrimSpace(value))
			return pid
		}
	}
	return 0
}

func updateDaemonController() service.NativeLifecycleController {
	if runtime.GOOS == "darwin" {
		return service.LaunchdController{Runner: service.ExecRunner{}, UID: os.Geteuid(), Label: service.DaemonLabel}
	}
	return daemonController(service.ExecRunner{}, "paperboatd.service", updateServiceDefinitionPath(runtime.GOOS))
}

// updateServiceEnvironment reads the namespace the daemon's system declaration, which root installed, gives it.
// Without systemd (a container) the operator wrote the declaration it is started from.
func updateServiceEnvironment(platform, home string) (map[string]string, error) {
	owner := 0
	if platform == "linux" && containerRoot(home) != "" {
		owner = os.Geteuid()
	}
	return readServiceEnvironment(platform, home, daemonDeclarationPath(platform, home, "paperboatd.service"), owner)
}

func readServiceEnvironment(platform, home, path string, uid int) (map[string]string, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != uid || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 || info.Size() < 1 || info.Size() > 64<<10 {
		return nil, localapi.ErrUnsafeSocket
	}
	body, err := io.ReadAll(io.LimitReader(file, (64<<10)+1))
	if err != nil || len(body) > 64<<10 {
		return nil, errors.Join(localapi.ErrInvalidConfig, err)
	}
	values := map[string]string{}
	if platform == "darwin" {
		var declaration struct {
			Environment map[string]string `plist:"EnvironmentVariables"`
		}
		if _, err := plist.Unmarshal(body, &declaration); err != nil {
			return nil, err
		}
		values = declaration.Environment
	} else {
		options, err := unit.DeserializeOptions(bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		for _, option := range options {
			if option.Section != "Service" || option.Name != "Environment" {
				continue
			}
			value, err := strconv.Unquote(option.Value)
			if err != nil {
				return nil, localapi.ErrInvalidConfig
			}
			value = strings.ReplaceAll(strings.ReplaceAll(value, "%%", "%"), "$$", "$")
			key, value, ok := strings.Cut(value, "=")
			if !ok {
				return nil, localapi.ErrInvalidConfig
			}
			values[key] = value
		}
	}
	environment := map[string]string{"HOME": home}
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "PAPERBOAT_RUNTIME_STATE_ROOT"} {
		if value := values[key]; value != "" {
			if !filepath.IsAbs(value) || filepath.Clean(value) != value || strings.ContainsAny(value, "\x00\r\n") {
				return nil, localapi.ErrInvalidConfig
			}
			environment[key] = value
		}
	}
	return environment, nil
}

func updateServiceDefinitionPath(platform string) string {
	home, _ := updateHomeDir()
	return daemonDeclarationPath(platform, home, "paperboatd.service")
}

// daemonDeclarationPath is where the named daemon-set unit is declared (macOS: the daemon's LaunchDaemon).
func daemonDeclarationPath(platform, home, unit string) string {
	if platform == "darwin" {
		return filepath.Join(string(filepath.Separator), "Library", "LaunchDaemons", service.DaemonLabel+".plist")
	}
	if root := updateContainerRoot(home); root != "" {
		// Without systemd paperboatd is the detached supervisor pb pair/login started from its own unit.
		return ContainerSupervisorPath(root, os.Getenv("XDG_STATE_HOME"))
	}
	return filepath.Join("/etc/systemd/system", unit)
}

// ContainerSupervisorPath is the unit the detached supervisor (`pb daemon --foreground`) runs from on a host without
// systemd: <XDG state, else home/.local/state>/paperboat-container/supervisor.service.
func ContainerSupervisorPath(home, xdgStateHome string) string {
	stateBase := filepath.Join(home, ".local", "state")
	if filepath.IsAbs(xdgStateHome) {
		stateBase = xdgStateHome
	}
	return filepath.Join(filepath.Clean(stateBase), "paperboat-container", "supervisor.service")
}
