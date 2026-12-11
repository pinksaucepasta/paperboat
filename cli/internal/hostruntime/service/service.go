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
	Label         = "com.pinksaucepasta.paperboat.runtime-host"
	ConfigLabel   = "com.pinksaucepasta.paperboat.runtime-config"
	ConfigUnit    = "paperboat-runtime-config.service"
	DaemonLabel   = "com.pinksaucepasta.paperboatd"
	ConfigKind    = "config"
	DaemonKind    = "daemon"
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
	Platform    string
	Kind        string
	ConfigRoot  string
	Executable  string
	User        string
	Group       string
	Arguments   []string
	Environment map[string]string
	// AccountReadableDefinition permits the enrolled account to verify its
	// nonsecret declaration while retaining root-only publication authority.
	AccountReadableDefinition bool
	// UpgradeMode controls only service-definition activation: with UpgradeReload a rewritten
	// declaration does not restart the running service. The empty value preserves the
	// restart-on-upgrade behavior.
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
	if config.Kind != ConfigKind && config.Kind != DaemonKind {
		return nil, ErrInvalidDefinition
	}
	if config.AccountReadableDefinition && config.Platform == "windows" {
		return nil, ErrInvalidDefinition
	}
	if config.Controller == nil || !filepath.IsAbs(config.ConfigRoot) || !filepath.IsAbs(config.Executable) || len(config.Arguments) == 0 || !safeAccount(config.User) || !safeAccount(config.Group) {
		return nil, ErrInvalidDefinition
	}
	// Executable validation concerns the filesystem on which this process is
	// running. Target-platform render tests may deliberately produce another
	// platform's declaration, but must still validate their local fixture using
	// the host filesystem's security model.
	if runtime.GOOS == "windows" {
		if err := safeExecutableWindows(config.Executable); err != nil {
			return nil, err
		}
	} else if err := safeExecutableForInstall(config.Executable); err != nil {
		return nil, err
	}
	if !safeValues([]string{config.Executable}) {
		return nil, ErrInvalidDefinition
	}
	if !safeValues(config.Arguments) || !safeEnvironment(config.Environment) || config.UpgradeMode != "" && config.UpgradeMode != UpgradeReload {
		return nil, ErrInvalidDefinition
	}
	var path string
	switch config.Platform {
	case "darwin":
		label := ConfigLabel
		if config.Kind == DaemonKind {
			label = DaemonLabel
		}
		path = filepath.Join(config.ConfigRoot, "Library", "LaunchDaemons", label+".plist")
	case "linux":
		unit := ConfigUnit
		if config.Kind == DaemonKind {
			unit = "paperboatd.service"
		}
		path = filepath.Join(config.ConfigRoot, "etc", "systemd", "system", unit)
		// Without systemd (a container) the operator's own process runs the declaration (DetachedController), so it
		// is written under that account's home, where the account can write it.
		if _, detached := config.Controller.(interface{ detachedDeclaration() }); detached {
			path = filepath.Join(config.ConfigRoot, ".config", "systemd", "user", unit)
		}
	case "windows":
		name := windowsConfiguredServiceName(config)
		if name == "" {
			return nil, ErrInvalidDefinition
		}
		// The SCM owns the executable registration. This file is a durable,
		// root-owned declaration used to recover and audit the exact service
		// arguments without asking the SCM to accept arbitrary input later.
		path = filepath.Join(`C:\ProgramData\Paperboat\services`, name+`.json`)
	default:
		return nil, ErrUnsupportedPlatform
	}
	return &Installer{config: config, definitionPath: path}, nil
}

func safeExecutableForInstall(path string) error {
	info, err := os.Lstat(path)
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
	// A service in UpgradeReload mode cannot be reloaded through launchd without restarting it,
	// and a systemd daemon-reload is unnecessary until the next boot for this
	// deliberately static definition. Keep the running process untouched.
	// Initial installation still starts it below.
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
// service manager to activate it.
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
		return nil, ErrUnsupportedPlatform
	}
	return renderSystemd(i.config)
}

func renderLaunchd(config Config) ([]byte, error) {
	label := ConfigLabel
	if config.Kind == DaemonKind {
		label = DaemonLabel
	}
	var keepAlive any = true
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

// restartBackoff is the restart pacing of the config unit. RestartSec=5s is the floor every systemd honours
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
	description := "Paperboat config sync"
	if config.Kind == DaemonKind {
		description = "Paperboat local daemon"
	}
	options := []*unit.UnitOption{
		unit.NewUnitOption("Unit", "Description", description),
		unit.NewUnitOption("Unit", "After", "local-fs.target"),
		unit.NewUnitOption("Unit", "StartLimitIntervalSec", "0"),
		unit.NewUnitOption("Service", "Type", "simple"),
		unit.NewUnitOption("Service", "User", config.User),
		unit.NewUnitOption("Service", "Group", config.Group),
	}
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
	options = append(options, unit.NewUnitOption("Service", "Restart", "always"))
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
		unit.NewUnitOption("Service", "NoNewPrivileges", "false"),
		// User-service mount isolation also creates a user namespace on Linux.
		// Unmapped root appears as nobody and cannot authenticate machineguard, and on
		// Ubuntu 24.04 AppArmor confines that namespace so the config worker cannot even
		// open "/" (EACCES), which left config sync pending forever.
		unit.NewUnitOption("Service", "PrivateTmp", "false"),
		unit.NewUnitOption("Install", "WantedBy", "multi-user.target"),
	)
	return io.ReadAll(unit.Serialize(options))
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

// WorkloadRestartExitCode is a workload's request to be started again at once: hostd switching mode after
// `pb service stop` or `pb service start`. The Windows service entry relaunches the workload in place (Unix hostd
// re-executes itself), so the switch is no SCM failure (7031/7024, startup-error.log, recovery delay); any other
// service manager restarts it as for any nonzero exit.
const WorkloadRestartExitCode = 75
