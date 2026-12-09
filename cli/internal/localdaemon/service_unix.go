//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

type serviceConfig struct {
	Platform string
	// Root is the filesystem root the system unit or LaunchDaemon declaration lives under: "/" unless a test sets it
	// (without systemd, the operator's home).
	Root        string
	Home        string
	Executable  string
	ConfigPath  string
	ServerURL   string
	Username    string
	Group       string
	UID         int
	Environment map[string]string
	Runner      hostservice.Runner
}

// ErrSystemServiceMissing reports no local daemon unit: the privileged install step writes it, not this package. Its
// own type names it in an error report's error_chain, which carries type names only (an errorString said nothing).
var ErrSystemServiceMissing error = systemServiceMissingError{}

type systemServiceMissingError struct{}

func (systemServiceMissingError) Error() string {
	return "the Paperboat local daemon service is not installed; run sudo pb install (or pb doctor --repair) to install it"
}

// InstallSystemService checks the local daemon unit the privileged install step wrote. It writes no unit file. A
// container runs the same `pb daemon` with no unit (no container-only branch here any more: one-service design).
// TODO(l9-p4): the remaining CLI-side unit control (start/stop/inspect, used by wait_command, local_access_apply,
// config_service_other and doctor_dependencies) goes once those callers ask paperboatd (adminapi) at integration.
func InstallSystemService(ctx context.Context, executable, configPath, serverURL string) error {
	state, err := inspectSystemService(ctx, executable)
	if err != nil {
		return err
	}
	if !state.Installed {
		return ErrSystemServiceMissing
	}
	return nil
}

// ReplaceSystemService checks the unit is installed and not disabled by the owner; the returned rollback has
// nothing to undo. A named version means the privileged install-supplied step already restarted the unit on it. With
// none this binds a new enrollment (pairing): the daemon is restarted so it starts from the credentials just written.
func ReplaceSystemService(ctx context.Context, executable, configPath, serverURL, version string) (func(context.Context) error, error) {
	noop := func(context.Context) error { return nil }
	if err := InstallSystemService(ctx, executable, configPath, serverURL); err != nil {
		return noop, err
	}
	if daemonServiceDisabled(ctx) {
		return noop, hostservice.ErrServiceDisabled
	}
	if version == "" {
		return noop, restartBoundDaemon(ctx)
	}
	return noop, nil
}

// inspectSystemService, restartBoundDaemon and daemonServiceDisabled are replaced in tests.
var (
	inspectSystemService = InspectSystemService
	restartBoundDaemon   = RestartCurrentUserForUpdate
)

// daemonServiceDisabled reports the owner's `launchctl disable` of the daemon.
var daemonServiceDisabled = func(ctx context.Context) bool {
	launchd, ok := updateDaemonController().(hostservice.LaunchdController)
	return ok && launchd.Disabled(ctx)
}

// RemoveSystemService stops the system daemon and frees its addresses; the privileged uninstall step that follows
// removes the units. The stop comes first because a running daemon still holds its socket.
func RemoveSystemService(ctx context.Context, executable string) error {
	if err := stopSystemDaemon(ctx, executable); err != nil {
		return err
	}
	return cleanupDaemonAddresses(ctx)
}

// stopSystemDaemon stops the loaded unit, running or waiting for a restart; replaced in tests, as is the cleanup.
var stopSystemDaemon = func(ctx context.Context, executable string) error {
	controller, path, err := currentUserLifecycle(executable)
	if err != nil {
		return err
	}
	return stopLoadedService(ctx, controller, path)
}

var cleanupDaemonAddresses = daemonrpc.CleanupUnusedAddresses

func stopLoadedService(ctx context.Context, controller hostservice.NativeLifecycleController, path string) error {
	state, err := controller.Inspect(ctx, path)
	if err != nil || !state.Registered {
		return err
	}
	return controller.Stop(ctx, path)
}

// removeService also removes the config sync service `pb config` installs beside the daemon: it
// belongs to the same enrollment, and left behind it crash-looped on the missing registration after
// pb uninstall or pb reset (macOS, 2026-11-04).
func removeService(ctx context.Context, config serviceConfig) error {
	definition, err := serviceDefinition(config)
	if err != nil {
		return err
	}
	if err := hostservice.Remove(ctx, definition); err != nil {
		return err
	}
	definition.Kind = hostservice.ConfigKind
	if config.Platform == "darwin" {
		definition.Controller = hostservice.LaunchdController{Runner: config.Runner, UID: config.UID, Label: hostservice.ConfigLabel}
	} else {
		definition.Controller = daemonController(config.Runner, hostservice.ConfigUnit,
			daemonDeclarationPath(config.Platform, config.Home, hostservice.ConfigUnit))
	}
	return hostservice.Remove(ctx, definition)
}

func currentUserServiceConfig(executable string) (serviceConfig, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return serviceConfig{}, err
	}
	account, err := user.Current()
	if err != nil {
		return serviceConfig{}, err
	}
	group, err := user.LookupGroupId(account.Gid)
	if err != nil {
		return serviceConfig{}, err
	}
	uid, err := strconv.Atoi(account.Uid)
	if err != nil {
		return serviceConfig{}, err
	}
	resolvedExecutable, err := endpointbinary.DaemonPathForRemoval(executable)
	if err != nil {
		return serviceConfig{}, err
	}
	environment := map[string]string{"HOME": home}
	for _, key := range []string{"XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR", "PAPERBOAT_RUNTIME_STATE_ROOT"} {
		if value := strings.TrimSpace(os.Getenv(key)); value != "" && filepath.IsAbs(value) {
			environment[key] = filepath.Clean(value)
		}
	}
	// A daemon started under the container supervisor (pb daemon --foreground) must know it: its container-mode
	// branches key on usermode.Env, which the supervisor sets on its children but this map would drop.
	if os.Getenv(usermode.Env) == "1" {
		environment[usermode.Env] = "1"
	}
	// The daemon must open the config the installing command used, byte for byte (a relative one made absolute).
	if value := os.Getenv(config.EnvConfigPath); value != "" {
		absolute, err := filepath.Abs(value)
		if err != nil {
			return serviceConfig{}, err
		}
		environment[config.EnvConfigPath] = absolute
	}
	return serviceConfig{
		Platform: runtime.GOOS, Home: home, Executable: resolvedExecutable,
		Username: account.Username, Group: group.Name, UID: uid,
		Environment: environment, Runner: hostservice.ExecRunner{},
	}, nil
}

func installService(ctx context.Context, config serviceConfig) error {
	if ctx == nil || !filepath.IsAbs(config.Home) || !filepath.IsAbs(config.Executable) || config.Username == "" || config.Group == "" || config.UID < 0 || config.Runner == nil || config.ConfigPath != "" && !filepath.IsAbs(config.ConfigPath) {
		return ErrInvalidInventoryConfig
	}
	if err := refuseOtherProfile(config); err != nil {
		return err
	}
	installer, err := newServiceInstaller(config)
	if err != nil {
		return err
	}
	if err := installer.Install(ctx); err != nil {
		return errors.Join(errors.New("install Paperboat local daemon service"), err)
	}
	return nil
}

func newServiceInstaller(config serviceConfig) (*hostservice.Installer, error) {
	definition, err := serviceDefinition(config)
	if err != nil {
		return nil, err
	}
	return hostservice.New(definition)
}

func serviceDefinition(config serviceConfig) (hostservice.Config, error) {
	if !filepath.IsAbs(config.Home) || !filepath.IsAbs(config.Executable) || config.Username == "" || config.Group == "" || config.UID < 0 || config.Runner == nil || config.ConfigPath != "" && !filepath.IsAbs(config.ConfigPath) {
		return hostservice.Config{}, ErrInvalidInventoryConfig
	}
	arguments := []string{"daemon"}
	if config.ConfigPath != "" {
		arguments = append(arguments, "--config", filepath.Clean(config.ConfigPath))
	}
	if strings.TrimSpace(config.ServerURL) != "" {
		arguments = append(arguments, "--server", strings.TrimSpace(config.ServerURL))
	}
	var controller hostservice.Controller
	switch config.Platform {
	case "darwin":
		controller = hostservice.LaunchdController{Runner: config.Runner, UID: config.UID, Label: hostservice.DaemonLabel}
	case "linux":
		controller = daemonController(config.Runner, "paperboatd.service", daemonDeclarationPath(config.Platform, config.Home, "paperboatd.service"))
	default:
		return hostservice.Config{}, hostservice.ErrUnsupportedPlatform
	}
	return hostservice.Config{
		Platform: config.Platform, Kind: hostservice.DaemonKind, ConfigRoot: serviceRoot(config),
		Executable: config.Executable, User: config.Username, Group: config.Group,
		Arguments: arguments, Environment: config.Environment, Controller: controller,
	}, nil
}

func serviceRoot(config serviceConfig) string {
	if config.Root != "" {
		return config.Root
	}
	if root := containerRoot(config.Home); config.Platform == "linux" && root != "" {
		return root
	}
	return "/"
}
