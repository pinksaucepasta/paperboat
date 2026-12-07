package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"

	"github.com/coreos/go-systemd/v22/unit"
	"howett.net/plist"
)

const (
	// Legacy labels remain for existing monolithic installations. New automatic
	// update installations use HostdKind and UpdaterKind below.
	Label             = "com.pinksaucepasta.paperboat.runtime-host"
	HostLabel         = "com.pinksaucepasta.paperboat.runtime-privileged"
	ConfigLabel       = "com.pinksaucepasta.paperboat.runtime-config"
	ConfigUnit        = "paperboat-runtime-config.service"
	DaemonLabel       = "com.pinksaucepasta.paperboatd"
	HostdLabel        = "com.pinksaucepasta.paperboat.hostd"
	UpdaterLabel      = "com.pinksaucepasta.paperboat.updated"
	WorkerKind        = "worker"
	HostKind          = "host"
	ConfigKind        = "config"
	DaemonKind        = "daemon"
	HostdKind         = "hostd"
	UpdaterKind       = "updater"
	CarrierKind       = "carrier"
	CarrierLabel      = "com.pinksaucepasta.paperboat.carrier"
	SessionOwnerKind  = "session-owner"
	SessionOwnerLabel = "com.pinksaucepasta.paperboat.session-owner"
	UpgradeReload     = "reload_only"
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

// NewPending constructs a declaration installer before a fresh fixed binary
// slot has been published. It is restricted to the privileged lifecycle
// composition path; ordinary callers must use New so executable ownership and
// mode are checked immediately.
func NewPending(config Config) (*Installer, error) {
	return newInstaller(config, true)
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
	if err := validateSessionOwnerConfig(config); err != nil {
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
		} else if config.Kind == SessionOwnerKind {
			label = SessionOwnerLabel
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
		} else if config.Kind == SessionOwnerKind {
			unit = "paperboat-session-owner.service"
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
		if config.Kind == SessionOwnerKind && !validWindowsSessionOwnerInstance(config.Instance) {
			return nil, ErrInvalidDefinition
		}
		if (config.Kind == CarrierKind || config.Kind == HostdKind) && (config.Instance != "" || !validSessionOwnerGeneration(config.Generation)) {
			return nil, ErrInvalidDefinition
		}
		if config.Kind != SessionOwnerKind && config.Kind != CarrierKind && config.Kind != HostdKind && !safeWindowsServiceKind(config.Kind, config.Instance) {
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

// Reconcile retains an already activated executable when only its declaration needs repair.
func (i *Installer) Reconcile(ctx context.Context) (func(context.Context) error, error) {
	previous, upgrading, err := i.writeDefinition(ctx)
	if err != nil {
		return nil, err
	}
	restore := func(recovery context.Context) error { return i.rollback(recovery, previous, upgrading) }
	definition, err := i.render()
	if err != nil {
		return restore, err
	}
	if upgrading && bytes.Equal(previous, definition) {
		return restore, nil
	}
	if err := i.config.Controller.Apply(ctx, i.definitionPath, upgrading); err != nil {
		return restore, fmt.Errorf("activate service declaration: %w", err)
	}
	return restore, nil
}

// Replace activates replaced executable bytes even when the declaration is
// unchanged. The caller restores its binary before invoking the returned rollback.
func (i *Installer) Replace(ctx context.Context) (func(context.Context) error, error) {
	previous, upgrading, err := i.writeDefinition(ctx)
	if err != nil {
		return nil, err
	}
	restore := func(recovery context.Context) error { return i.rollback(recovery, previous, upgrading) }
	if err := i.config.Controller.Apply(ctx, i.definitionPath, upgrading); err != nil {
		return restore, fmt.Errorf("activate replacement service: %w", err)
	}
	return restore, nil
}

func (i *Installer) Install(ctx context.Context) error {
	previous, upgrading, err := i.writeDefinition(ctx)
	if err != nil {
		return err
	}
	// A stable hostd cannot be reloaded through launchd without restarting it,
	// and a systemd daemon-reload is unnecessary until the next boot for this
	// deliberately static definition. Keep the process and every workload it
	// owns untouched. Initial installation still starts it below.
	if upgrading && i.config.UpgradeMode == UpgradeReload {
		return nil
	}
	definition, renderErr := i.render()
	if renderErr != nil {
		return renderErr
	}
	// Applying file-owned configuration must activate the current executable
	// and source snapshot even when its stable service declaration is unchanged.
	activateUpgrade := upgrading && (i.config.Kind == ConfigKind || !bytes.Equal(previous, definition)) && i.config.UpgradeMode != UpgradeReload
	if err := i.config.Controller.Apply(ctx, i.definitionPath, activateUpgrade); err != nil {
		rollbackErr := i.rollback(ctx, previous, upgrading)
		return errors.Join(fmt.Errorf("apply service declaration: %w", err), rollbackErr)
	}
	return nil
}

// writeDefinition publishes the exact declaration without asking the native
// service manager to activate it. LifecycleManager uses this as the prepare
// phase so enablement and start are separate, journaled mutations. The public
// Install method below retains its historical activate-on-first-install
// behavior for callers that do not need a multi-component transaction.
func (i *Installer) writeDefinition(ctx context.Context) (previous []byte, upgrading bool, resultErr error) {
	if i == nil || ctx == nil {
		return nil, false, ErrInvalidDefinition
	}
	if err := ensureRoot(i.config.ConfigRoot); err != nil {
		return nil, false, fmt.Errorf("prepare service config root: %w", err)
	}
	if i.config.Platform == "windows" {
		// Windows declarations live in the fixed machine state directory, not
		// under caller ConfigRoot. Fresh MSI and portable-host setup must be able
		// to create that protected declaration directory themselves; a plain
		// MkdirAll would leave C:\ProgramData\Paperboat writable by Users.
		if err := prepareAtomicDirectory(filepath.Dir(i.definitionPath)); err != nil {
			return nil, false, fmt.Errorf("prepare Windows service declaration root: %w", err)
		}
	}
	definition, err := i.render()
	if err != nil {
		return nil, false, fmt.Errorf("render service declaration: %w", err)
	}
	if i.config.Platform == "darwin" {
		if err := prepareServiceLogs(i.config, definition); err != nil {
			return nil, false, fmt.Errorf("prepare service diagnostics: %w", err)
		}
	}
	info, statErr := os.Lstat(i.definitionPath)
	upgrading = statErr == nil
	if statErr == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return nil, false, ErrInvalidDefinition
	}
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, false, statErr
	}
	if upgrading {
		previous, err = os.ReadFile(i.definitionPath)
		if err != nil {
			return nil, false, err
		}
	}
	if err := i.publishDefinitionBytes(definition); err != nil {
		return nil, false, fmt.Errorf("write service declaration: %w", err)
	}
	return previous, upgrading, nil
}

func (i *Installer) rollback(ctx context.Context, previous []byte, upgrading bool) error {
	if !upgrading {
		managerErr := i.config.Controller.Remove(ctx, i.definitionPath)
		removeErr := os.Remove(i.definitionPath)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		return errors.Join(managerErr, removeErr, syncServiceDirectory(filepath.Dir(i.definitionPath)))
	}
	if err := i.publishDefinitionBytes(previous); err != nil {
		return err
	}
	err := i.config.Controller.Apply(ctx, i.definitionPath, i.config.UpgradeMode != UpgradeReload)
	if errors.Is(err, ErrServiceDisabled) {
		return nil // the previous declaration is back and the owner's disable is kept
	}
	return err
}

// Remove removes an existing service when its executable may already be gone.
// It never returns an installer or starts a process; declaration validation and
// the configured service-manager identity remain identical to normal removal.
func Remove(ctx context.Context, config Config) error {
	if ctx == nil {
		return ErrInvalidDefinition
	}
	installer, err := newInstaller(config, true)
	if err != nil {
		return err
	}
	info, err := os.Lstat(installer.definitionPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidDefinition
	}
	return installer.Uninstall(ctx)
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

// ExecutablePath is the image this declaration will activate.
func (i *Installer) ExecutablePath() string { return i.config.Executable }

// VerifyPublishedDefinition checks that the fixed native declaration still
// names this exact source and configuration without publishing or restarting it.
func (i *Installer) VerifyPublishedDefinition() error {
	actual, err := readNativeDefinition(i.definitionPath)
	if err != nil {
		return err
	}
	want, err := i.render()
	if err != nil {
		return err
	}
	if !sameDefinition(actual, want) {
		return ErrInvalidDefinition
	}
	return nil
}

// sameDefinition is whether a published declaration is the one want renders. The labels people read (a Windows service's
// display name and description, a systemd unit's Description) are not compared: 252b2ada1 changed them and every install over a
// build that published the old ones failed "invalid service definition" (Windows test machine, 2026-11-19). The executable, arguments, account
// and environment still are; a launchd plist has no such field and compares byte for byte.
func sameDefinition(actual, want []byte) bool {
	if bytes.Equal(actual, want) {
		return true
	}
	return sameJSONDefinition(actual, want) || sameUnitDefinition(actual, want)
}

func sameJSONDefinition(actual, want []byte) bool {
	var left, right map[string]any
	if json.Unmarshal(actual, &left) != nil || json.Unmarshal(want, &right) != nil {
		return false
	}
	for _, field := range []string{"display_name", "description"} {
		delete(left, field)
		delete(right, field)
	}
	return reflect.DeepEqual(left, right)
}

func sameUnitDefinition(actual, want []byte) bool {
	left, leftErr := unit.DeserializeOptions(bytes.NewReader(actual))
	right, rightErr := unit.DeserializeOptions(bytes.NewReader(want))
	if leftErr != nil || rightErr != nil || len(left) == 0 || len(right) == 0 {
		return false
	}
	strip := func(options []*unit.UnitOption) []*unit.UnitOption {
		kept := options[:0:0]
		for _, option := range options {
			if option.Section != "Unit" || option.Name != "Description" {
				kept = append(kept, option)
			}
		}
		return kept
	}
	return unit.AllMatch(strip(left), strip(right))
}

// VerifyDefinitionNames accepts a declaration, whichever build rendered it, that names
// every given token: a declaration of unknown content, or one for another owner, is refused.
func (i *Installer) VerifyDefinitionNames(tokens ...string) error {
	actual, err := readNativeDefinition(i.definitionPath)
	if err != nil {
		return err
	}
	for _, token := range tokens {
		if token == "" || !bytes.Contains(actual, []byte(token)) {
			return ErrInvalidDefinition
		}
	}
	return nil
}

// Render returns the declaration this build renders for the installer's config.
func (i *Installer) Render() ([]byte, error) { return i.render() }

func (i *Installer) render() ([]byte, error) {
	if i.config.Rendered != nil {
		if len(i.config.Rendered) == 0 || len(i.config.Rendered) > renderedLimit {
			return nil, ErrInvalidDefinition
		}
		return bytes.Clone(i.config.Rendered), nil
	}
	if i.config.Platform == "darwin" {
		return renderLaunchd(i.config)
	}
	if i.config.Platform == "windows" {
		return renderWindowsService(i.config)
	}
	return renderSystemd(i.config)
}

func renderLaunchd(config Config) ([]byte, error) {
	label := Label
	if config.Kind == HostKind {
		label = HostLabel
	} else if config.Kind == HostdKind {
		label = HostdLabel
	} else if config.Kind == CarrierKind {
		label = CarrierLabel
	} else if config.Kind == SessionOwnerKind {
		label = SessionOwnerLabel
	} else if config.Kind == UpdaterKind {
		label = UpdaterLabel
	} else if config.Kind == ConfigKind {
		label = ConfigLabel
	} else if config.Kind == DaemonKind {
		label = DaemonLabel
	}
	if config.Instance != "" {
		label += "." + config.Instance
	}
	if config.Generation != "" {
		label += "." + config.Generation
	}
	// A retired carrier or hostd generation exits 0 once its work is done and must stay down;
	// any failure still restarts it.
	var keepAlive any = true
	if generationalUnit(config) {
		keepAlive = map[string]bool{"SuccessfulExit": false}
	}
	definition := struct {
		Label                string            `plist:"Label"`
		ProcessType          string            `plist:"ProcessType"`
		UserName             string            `plist:"UserName,omitempty"`
		GroupName            string            `plist:"GroupName,omitempty"`
		ProgramArguments     []string          `plist:"ProgramArguments"`
		EnvironmentVariables map[string]string `plist:"EnvironmentVariables"`
		RunAtLoad            bool              `plist:"RunAtLoad"`
		KeepAlive            any               `plist:"KeepAlive"`
		Umask                uint64            `plist:"Umask"`
		StandardOutPath      string            `plist:"StandardOutPath,omitempty"`
		StandardErrorPath    string            `plist:"StandardErrorPath,omitempty"`
	}{
		Label: label, ProcessType: "Background",
		ProgramArguments:     append([]string{config.Executable}, config.Arguments...),
		EnvironmentVariables: config.Environment, RunAtLoad: true, KeepAlive: keepAlive, Umask: 0o77,
	}
	if config.Kind == WorkerKind || config.Kind == HostKind || config.Kind == HostdKind || config.Kind == UpdaterKind || config.Kind == SessionOwnerKind || config.Kind == CarrierKind {
		definition.StandardOutPath = RetiredGenerationLogPath(label)
		definition.StandardErrorPath = definition.StandardOutPath
	}
	if config.Kind == DaemonKind {
		// The operator's own Library/Logs: the system declaration's root is "/", where the account cannot write.
		definition.StandardOutPath = DaemonLogPath(cmp.Or(config.Environment["HOME"], config.ConfigRoot))
		definition.StandardErrorPath = definition.StandardOutPath
	}
	// Every service is a LaunchDaemon: launchd would run it as root without an explicit identity, so each
	// kind (the operator-account daemon and config worker included) names its account.
	definition.UserName, definition.GroupName = config.User, config.Group
	return plist.MarshalIndent(definition, plist.XMLFormat, "  ")
}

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

func renderSystemd(config Config) ([]byte, error) {
	description := "Paperboat host runtime"
	if config.Kind == HostKind {
		description = "Paperboat host service"
	} else if config.Kind == HostdKind {
		description = "Paperboat stable host supervisor"
	} else if config.Kind == CarrierKind {
		description = "Paperboat independent native carrier"
	} else if config.Kind == UpdaterKind {
		description = "Paperboat signed update service"
	} else if config.Kind == ConfigKind {
		description = "Paperboat config sync"
	} else if config.Kind == DaemonKind {
		description = "Paperboat local daemon"
	}
	after := "local-fs.target"
	if config.Kind == UpdaterKind {
		after = "local-fs.target network-online.target"
	}
	options := []*unit.UnitOption{
		unit.NewUnitOption("Unit", "Description", description),
		unit.NewUnitOption("Unit", "After", after),
		unit.NewUnitOption("Unit", "StartLimitIntervalSec", "0"),
	}
	if config.Kind == UpdaterKind {
		options = append(options,
			unit.NewUnitOption("Unit", "Wants", "network-online.target"),
			unit.NewUnitOption("Service", "Nice", UpdateNice),
			unit.NewUnitOption("Service", "IOSchedulingClass", UpdateIOClass),
		)
	}
	systemService := config.Kind == WorkerKind || config.Kind == HostKind || config.Kind == HostdKind || config.Kind == UpdaterKind || config.Kind == SessionOwnerKind || config.Kind == CarrierKind
	notify := systemService
	serviceType := "simple"
	if notify {
		serviceType = "notify"
	}
	options = append(options, unit.NewUnitOption("Service", "Type", serviceType))
	options = append(options,
		unit.NewUnitOption("Service", "User", config.User),
		unit.NewUnitOption("Service", "Group", config.Group),
	)
	var command strings.Builder
	command.WriteString(systemdEscape(config.Executable))
	for _, argument := range config.Arguments {
		command.WriteByte(' ')
		command.WriteString(systemdEscape(argument))
	}
	options = append(options, unit.NewUnitOption("Service", "ExecStart", command.String()))
	for _, key := range sortedKeys(config.Environment) {
		options = append(options, unit.NewUnitOption("Service", "Environment", systemdEscape(key+"="+config.Environment[key])))
	}
	for _, name := range sortedKeys(config.EncryptedCredentials) {
		options = append(options, unit.NewUnitOption("Service", "LoadCredentialEncrypted", name+":"+config.EncryptedCredentials[name]))
	}
	if len(config.EncryptedCredentials) > 0 {
		options = append(options, unit.NewUnitOption("Service", "PrivateMounts", "true"))
	}
	restart := "always"
	if generationalUnit(config) {
		// A retired generation exits 0 after its last connection or hand-over; it must stay down.
		restart = "on-failure"
	}
	options = append(options, unit.NewUnitOption("Service", "Restart", restart))
	if config.Kind == DaemonKind {
		// An update ends the daemon so the manager starts it again (the operator cannot restart a system unit), and
		// each of those counts as an automatic restart: a growing delay soon held every update for 30 s.
		options = append(options, unit.NewUnitOption("Service", "RestartSec", "1s"))
	} else {
		options = append(options, restartBackoff...)
	}
	options = append(options,
		unit.NewUnitOption("Service", "TimeoutStopSec", "60s"),
		unit.NewUnitOption("Service", "KillMode", "mixed"),
		unit.NewUnitOption("Service", "UMask", "0077"),
		unit.NewUnitOption("Service", "LimitCORE", "0"),
	)
	if notify {
		options = append(options,
			unit.NewUnitOption("Service", "NotifyAccess", "main"),
			// A frozen host (VM pause, memory thrash) freezes systemd too and resumes it first, so a short
			// limit kills every healthy unit at once. hostd's own worker liveness (2 min) catches hangs inside.
			unit.NewUnitOption("Service", "WatchdogSec", "300s"),
			unit.NewUnitOption("Service", "TimeoutAbortSec", "10s"),
		)
	}
	if systemService {
		directory := systemDirectoryName(config.Kind)
		if config.Instance != "" {
			directory += "-" + config.Instance
		}
		if config.Kind == SessionOwnerKind && config.Generation != "" {
			directory += "-" + config.Generation
		}
		runtimeDirectory := directory
		if config.Kind == CarrierKind {
			// The carrier's control socket is in the common control
			// directory. It must exist before the carrier starts after reboot.
			runtimeDirectory += " paperboat-hostd"
			if config.Instance != "" {
				runtimeDirectory += "-" + config.Instance
			}
		}
		runtimeDirectoryMode := "0755"
		if config.Kind == HostdKind || config.Kind == SessionOwnerKind || config.Kind == CarrierKind {
			// hostdproto requires its socket directory to be private to the
			// enrolled account. systemd must not pre-create it world-readable.
			runtimeDirectoryMode = "0700"
		}
		if config.Kind == HostdKind || config.Kind == CarrierKind {
			// Both claimants must preserve the shared control namespace: stopping
			// either service must not unlink the other service's live sockets.
			options = append(options, unit.NewUnitOption("Service", "RuntimeDirectoryPreserve", "yes"))
		}
		stateDirectoryMode := "0700"
		if directory == "paperboat" {
			// The host service's state directory also holds the public operator marker and the operator's hostd token:
			// 0700 here hid both from the operator on every start of this unit. Each file keeps its own mode.
			stateDirectoryMode = "0755"
		}
		options = append(options,
			unit.NewUnitOption("Service", "RuntimeDirectory", runtimeDirectory),
			unit.NewUnitOption("Service", "RuntimeDirectoryMode", runtimeDirectoryMode),
			unit.NewUnitOption("Service", "StateDirectory", directory),
			unit.NewUnitOption("Service", "StateDirectoryMode", stateDirectoryMode),
			unit.NewUnitOption("Service", "CacheDirectory", directory),
			unit.NewUnitOption("Service", "CacheDirectoryMode", "0750"),
		)
	}
	noNewPrivileges := "false"
	// Hostd owns interactive PTYs. Its child shells must retain the enrolled
	// user's normal ability to run setuid programs such as sudo. Linux cannot
	// clear NoNewPrivileges after systemd sets it on the parent service.
	if config.Kind == HostKind || config.Kind == UpdaterKind {
		noNewPrivileges = "true"
	}
	options = append(options, unit.NewUnitOption("Service", "NoNewPrivileges", noNewPrivileges))
	privateTmp := "true"
	if config.Kind == DaemonKind || config.Kind == ConfigKind {
		// User-service mount isolation also creates a user namespace on Linux.
		// Unmapped root appears as nobody and cannot authenticate machineguard, and on
		// Ubuntu 24.04 AppArmor confines that namespace so the config worker cannot even
		// open "/" (EACCES), which left config sync pending forever.
		privateTmp = "false"
	}
	if config.Kind == SessionOwnerKind {
		// The session owner hosts the user's shells and exec processes: they see the machine's real /tmp, as over
		// ssh, tmux or Tailscale SSH (a file made in /tmp over ssh was invisible in a pb shell and vice versa).
		privateTmp = "false"
	}
	options = append(options, unit.NewUnitOption("Service", "PrivateTmp", privateTmp))
	options = append(options, unit.NewUnitOption("Install", "WantedBy", "multi-user.target"))
	return io.ReadAll(unit.Serialize(options))
}

func systemDirectoryName(kind string) string {
	switch kind {
	case HostdKind:
		return "paperboat-hostd"
	case CarrierKind:
		return "paperboat-carrier"
	case SessionOwnerKind:
		return "paperboat-session-owner"
	case UpdaterKind:
		return "paperboat-updated"
	default:
		return "paperboat"
	}
}

func systemdEscape(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, `%`, `%%`)
	value = strings.ReplaceAll(value, `$`, `$$`)
	return `"` + value + `"`
}

func atomicWrite(path string, data []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	if err := prepareAtomicDirectory(directory); err != nil {
		return err
	}
	return writeServiceDefinition(path, data, mode)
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
func sortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func ensureRoot(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return err
		}
		info, err = os.Lstat(path)
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidDefinition
	}
	return nil
}

// PublishDefinition records the exact native service target without starting
// or stopping it. A transaction owner performs SCM cutover and rollback.
func (i *Installer) PublishDefinition(ctx context.Context) error {
	_, _, err := i.writeDefinition(ctx)
	return err
}

// WorkloadRestartExitCode is a workload's request to be started again at once: hostd switching mode after
// `pb service stop` or `pb service start`. The Windows service entry relaunches the workload in place (Unix hostd
// re-executes itself), so the switch is no SCM failure (7031/7024, startup-error.log, recovery delay); any other
// service manager restarts it as for any nonzero exit.
const WorkloadRestartExitCode = 75
