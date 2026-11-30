//go:build darwin || linux

package localdaemon

import (
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/daemonrpc"
	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

type serviceConfig struct {
	Platform    string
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

func InstallCurrentUserService(ctx context.Context, executable, configPath, serverURL string) error {
	resolved, err := endpointbinary.Daemon(executable)
	if err != nil {
		return err
	}
	config, err := currentUserServiceConfig(executable)
	if err != nil {
		return err
	}
	config.Executable = resolved
	config.ConfigPath, config.ServerURL = configPath, serverURL
	return installService(ctx, config)
}

// ReplaceCurrentUserService retains the previous declaration until the supplied
// binary installation passes readiness. Rollback also removes a new service.
func ReplaceCurrentUserService(ctx context.Context, executable, configPath, serverURL, version string) (func(context.Context) error, error) {
	resolved, err := endpointbinary.Daemon(executable)
	if err != nil {
		return nil, err
	}
	config, err := currentUserServiceConfig(executable)
	if err != nil {
		return nil, err
	}
	config.Executable, config.ConfigPath, config.ServerURL = resolved, configPath, serverURL
	if err := refuseOtherProfile(config); err != nil {
		return nil, err
	}
	installer, err := newServiceInstaller(config)
	if err != nil {
		return nil, err
	}
	// Supplied-install validation already activated this version. Preserve that
	// process while still activating any changed service declaration.
	replace := installer.Replace
	if version != "" {
		probe, probeErr := ProbeCurrentUserForUpdate(ctx)
		if probeErr == nil && probe.Running && probe.Version == version && probe.State != "starting" && probe.State != "stopping" {
			replace = installer.Reconcile
		}
	}
	var restore func(context.Context) error
	err = handOverVaultCustody(ctx, currentUserDaemonClient, func() (replaceErr error) {
		restore, replaceErr = replace(ctx)
		return replaceErr
	})
	return restore, err
}

func RemoveCurrentUserService(ctx context.Context, executable string) error {
	config, err := currentUserServiceConfig(executable)
	if err != nil {
		return err
	}
	if err := removeService(ctx, config); err != nil {
		return err
	}
	return daemonrpc.CleanupUnusedAddresses(ctx)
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
		definition.Controller = hostservice.LaunchdController{Runner: config.Runner, UID: config.UID, Label: hostservice.ConfigLabel, UserDomain: true}
	} else {
		definition.Controller = userDaemonController(config.Runner, hostservice.ConfigUnit, config.UID,
			filepath.Join(filepath.Dir(updateServiceDefinitionPath(config.Platform, config.Home, config.UID)), hostservice.ConfigUnit))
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
		controller = hostservice.LaunchdController{Runner: config.Runner, UID: config.UID, Label: hostservice.DaemonLabel, UserDomain: true}
	case "linux":
		controller = userDaemonController(config.Runner, "paperboatd.service", config.UID, updateServiceDefinitionPath(config.Platform, config.Home, config.UID))
	default:
		return hostservice.Config{}, hostservice.ErrUnsupportedPlatform
	}
	return hostservice.Config{
		Platform: config.Platform, Kind: hostservice.DaemonKind, ConfigRoot: hostservice.UserServiceRoot(config.Platform, config.Home, config.UID),
		Executable: config.Executable, User: config.Username, Group: config.Group,
		Arguments: arguments, Environment: config.Environment, Controller: controller,
	}, nil
}
