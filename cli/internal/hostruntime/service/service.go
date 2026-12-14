package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/coreos/go-systemd/v22/unit"
)

const (
	// Legacy labels remain for existing monolithic installations. New automatic
	// update installations use HostdKind and UpdaterKind below.
	Label         = "com.pinksaucepasta.paperboat.runtime-host"
	HostLabel     = "com.pinksaucepasta.paperboat.runtime-privileged"
	ConfigLabel   = "com.pinksaucepasta.paperboat.runtime-config"
	ConfigUnit    = "paperboat-runtime-config.service"
	DaemonLabel   = "com.pinksaucepasta.paperboatd"
	HostdLabel    = "com.pinksaucepasta.paperboat.hostd"
	UpdaterLabel  = "com.pinksaucepasta.paperboat.updated"
	WorkerKind    = "worker"
	HostKind      = "host"
	ConfigKind    = "config"
	DaemonKind    = "daemon"
	HostdKind     = "hostd"
	UpdaterKind   = "updater"
	CarrierKind   = "carrier"
	CarrierLabel  = "com.pinksaucepasta.paperboat.carrier"
	UpgradeReload = "reload_only"
)

var (
	ErrInvalidDefinition = errors.New("invalid service definition")
	// ErrUndeclaredService: the service manager has the service, but its declaration (the ownership proof) is gone.
	ErrUndeclaredService   = errors.New("registered service has no declaration")
	ErrUnsupportedPlatform = errors.New("unsupported service platform")
)

// prepareServiceLogs is a variable so definition tests need not own the machine's log directory.
var prepareServiceLogs = prepareNativeServiceLogs

type Controller interface {
	Apply(context.Context, string, bool) error
	Remove(context.Context, string) error
}
type Config struct {
	Platform             string
	Kind                 string
	Instance             string
	Generation           string
	ConfigRoot           string
	ExecutableSHA256     string
	ExecutableLength     int64
	Executable           string
	User                 string
	Group                string
	Arguments            []string
	Environment          map[string]string
	EncryptedCredentials map[string]string
	// AccountReadableDefinition permits the native carrier to verify its
	// nonsecret declaration while retaining root-only publication authority.
	AccountReadableDefinition bool
	// UpgradeMode controls only service-definition activation. The stable hostd
	// service must not be restarted merely because its definition is rewritten:
	// ordinary releases replace a child runtime under hostd ownership instead.
	// The empty value preserves the legacy restart-on-upgrade behavior.
	UpgradeMode string
	Controller  Controller
	// Rendered is the declaration as the build that runs it rendered it. An update's
	// helper is the previous build, so it installs the candidate's own render
	// instead of rendering the candidate's unit with its own code.
	Rendered []byte
}

// renderedLimit bounds a declaration rendered by another build.
const renderedLimit = 64 << 10

type Installer struct {
	config         Config
	definitionPath string
}

func New(config Config) (*Installer, error) {
	return newInstaller(config, false)
}

// newInstaller also serves host-install recovery before the first binary slot
// exists and removal after an executable is lost. It still validates the fixed
// path and every declaration field; allowMissing is never exposed through the
// ordinary New constructor.
func newInstaller(config Config, allowMissingExecutable bool) (*Installer, error) {
	if config.AccountReadableDefinition && (config.Kind != CarrierKind && config.Kind != DaemonKind && config.Kind != ConfigKind || config.Platform == "windows" || len(config.EncryptedCredentials) != 0) {
		return nil, ErrInvalidDefinition
	}
	if err := validateCarrierConfig(config); err != nil {
		return nil, err
	}
	if err := validateGenerationConfig(config); err != nil {
		return nil, err
	}
	if config.Kind == "" {
		config.Kind = WorkerKind
	}
	if config.Controller == nil || !filepath.IsAbs(config.ConfigRoot) || !filepath.IsAbs(config.Executable) || len(config.Arguments) == 0 || !safeAccount(config.User) || !safeAccount(config.Group) {
		return nil, ErrInvalidDefinition
	}
	// Executable validation concerns the filesystem on which this process is
	// running. Target-platform render tests may deliberately produce another
	// platform's declaration, but must still validate their local fixture using
	// the host filesystem's security model.
	missingExecutable := false
	if allowMissingExecutable {
		_, statErr := os.Lstat(config.Executable)
		missingExecutable = errors.Is(statErr, os.ErrNotExist)
	}
	if runtime.GOOS == "windows" {
		if !missingExecutable {
			if err := safeExecutableWindows(config.Executable); err != nil {
				return nil, err
			}
		}
	} else if !missingExecutable {
		if err := safeExecutableForInstall(config.Executable, false); err != nil {
			return nil, err
		}
	}
	if !safeValues([]string{config.Executable}) {
		return nil, ErrInvalidDefinition
	}
	if !safeValues(config.Arguments) || !safeEnvironment(config.Environment) || !safeEncryptedCredentials(config) || config.UpgradeMode != "" && config.UpgradeMode != UpgradeReload {
		return nil, ErrInvalidDefinition
	}
	var path string
	switch config.Platform {
	case "darwin":
		label := Label
		if config.Kind == HostKind {
			label = HostLabel
		} else if config.Kind == HostdKind {
			label = HostdLabel
		} else if config.Kind == CarrierKind {
			label = CarrierLabel
		} else if config.Kind == UpdaterKind {
			label = UpdaterLabel
		} else if config.Kind == ConfigKind {
			label = ConfigLabel
		} else if config.Kind == DaemonKind {
			label = DaemonLabel
		} else if config.Kind != WorkerKind {
			return nil, ErrInvalidDefinition
		}
		if config.Instance != "" {
			if !safeInstance(config.Instance) || config.Kind == ConfigKind || config.Kind == DaemonKind {
				return nil, ErrInvalidDefinition
			}
			label += "." + config.Instance
		}
		directory := "LaunchDaemons"
		if config.Generation != "" {
			label += "." + config.Generation
		}
		path = filepath.Join(config.ConfigRoot, "Library", directory, label+".plist")
	case "linux":
		unit := "paperboat-runtime-host.service"
		if config.Kind == HostKind {
			unit = "paperboat-runtime-privileged.service"
		} else if config.Kind == HostdKind {
			unit = "paperboat-hostd.service"
		} else if config.Kind == CarrierKind {
			unit = "paperboat-carrier.service"
		} else if config.Kind == UpdaterKind {
			unit = "paperboat-updated.service"
		} else if config.Kind == ConfigKind || config.Kind == DaemonKind {
			unit = ConfigUnit
			if config.Kind == DaemonKind {
				unit = "paperboatd.service"
			}
		} else if config.Kind != WorkerKind && config.Kind != HostdKind && config.Kind != UpdaterKind {
			return nil, ErrInvalidDefinition
		}
		if config.Instance != "" {
			if !safeInstance(config.Instance) || config.Kind == ConfigKind || config.Kind == DaemonKind {
				return nil, ErrInvalidDefinition
			}
			unit = strings.TrimSuffix(unit, ".service") + "-" + config.Instance + ".service"
		}
		if config.Generation != "" {
			unit = strings.TrimSuffix(unit, ".service") + "-" + config.Generation + ".service"
		}
		path = filepath.Join(config.ConfigRoot, "etc", "systemd", "system", unit)
		// Without systemd (a container) the operator's own process runs the declaration (DetachedController), so it
		// is written under that account's home, where the account can write it.
		if _, detached := config.Controller.(interface{ detachedDeclaration() }); detached && (config.Kind == ConfigKind || config.Kind == DaemonKind) {
			path = filepath.Join(config.ConfigRoot, ".config", "systemd", "user", unit)
		}
	case "windows":
		if (config.Kind == CarrierKind || config.Kind == HostdKind) && (config.Instance != "" || !validGeneration(config.Generation)) {
			return nil, ErrInvalidDefinition
		}
		if config.Kind != CarrierKind && config.Kind != HostdKind && !safeWindowsServiceKind(config.Kind, config.Instance) {
			return nil, ErrInvalidDefinition
		}
		// The SCM owns the executable registration. This file is a durable,
		// root-owned declaration used to recover and audit the exact service
		// arguments without asking the SCM to accept arbitrary input later.
		path = filepath.Join(`C:\ProgramData\Paperboat\services`, windowsConfiguredServiceName(config)+`.json`)
	default:
		return nil, ErrUnsupportedPlatform
	}
	return &Installer{config: config, definitionPath: path}, nil
}

func safeInstance(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func safeExecutableForInstall(path string, allowMissing bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return ErrInvalidDefinition
	}
	return nil
}

func (i *Installer) Uninstall(ctx context.Context) error {
	if err := i.config.Controller.Remove(ctx, i.definitionPath); err != nil {
		return err
	}
	if err := os.Remove(i.definitionPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncServiceDirectory(filepath.Dir(i.definitionPath))
}
func (i *Installer) DefinitionPath() string { return i.definitionPath }

// UpdateNice is the update scheduling priority: it leaves interactive runtime work ahead of bulk install I/O.
const UpdateNice = "10"
const UpdateIOClass = "idle"

// restartBackoff is the restart pacing of every Paperboat unit but the local daemon. RestartSec=5s is the floor every systemd honours
// (tailscaled.service sets only Restart=on-failure; we add a multi-second floor so a crash loop cannot spin). Units
// that keep systemd's default start limit (the activation helper) need it above 2 s: 5 starts in 10 s would leave
// the unit failed for good. systemd >= 254
// also knows RestartSteps and RestartMaxDelaySec, which grow the delay from RestartSec to the maximum over the
// steps (src/core/service.c service_restart_usec_nth); older systemd (Ubuntu 22.04 has 249, Debian 12 has 252)
// ignores those two keys and keeps the fixed delay. Only keys 249 already parses may differ in meaning there.
var restartBackoff = []*unit.UnitOption{
	unit.NewUnitOption("Service", "RestartSec", "5s"),
	unit.NewUnitOption("Service", "RestartSteps", "3"),
	unit.NewUnitOption("Service", "RestartMaxDelaySec", "30s"),
}

func safeExecutable(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Mode().Perm()&0o111 == 0 || info.Mode().Perm()&0o022 != 0 {
		return ErrInvalidDefinition
	}
	return nil
}
func safeValues(values []string) bool {
	for _, value := range values {
		if value == "" || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
	}
	return true
}
func safeEnvironment(environment map[string]string) bool {
	for key, value := range environment {
		if !safeEnvironmentKey(key) || !safeValues([]string{value}) {
			return false
		}
	}
	return true
}

func safeEncryptedCredentials(config Config) bool {
	if len(config.EncryptedCredentials) == 0 {
		return true
	}
	if config.Platform != "linux" || config.Kind != HostdKind || len(config.EncryptedCredentials) != 1 {
		return false
	}
	for name, path := range config.EncryptedCredentials {
		if name != "paperboat-environment-host-key" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsAny(path, "\x00\r\n") {
			return false
		}
	}
	return true
}

func safeEnvironmentKey(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if !(char == '_' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func safeAccount(value string) bool {
	if value == "" || len(value) > 128 {
		return false
	}
	for index, char := range value {
		if !(char == '_' || char == '-' || index > 0 && index < len(value)-1 && char == '.' && value[index-1] != '.' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

// WorkloadRestartExitCode is a workload's request to be started again at once: hostd switching mode after
// `pb service stop` or `pb service start`. The Windows service entry relaunches the workload in place (Unix hostd
// re-executes itself), so the switch is no SCM failure (7031/7024, startup-error.log, recovery delay); any other
// service manager restarts it as for any nonzero exit.
const WorkloadRestartExitCode = 75
