//go:build windows

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

const (
	windowsServiceDefinitionRoot   = `C:\ProgramData\Paperboat\services`
	windowsServiceDeleteTimeout    = 30 * time.Second
	windowsServiceDeleteDelay      = 500 * time.Millisecond
	windowsServiceOperationTimeout = 30 * time.Second
	// Instances are an internal qualification/test seam. Empty instances keep
	// the one fixed service name used by a normal installation; a non-empty
	// instance gets a bounded role-prefixed name so an acceptance run cannot
	// collide with an existing Paperboat service by accident.
	windowsServiceInstanceMax = 64
)

type windowsServiceDefinition struct {
	Schema           string            `json:"schema"`
	Name             string            `json:"name"`
	DisplayName      string            `json:"display_name"`
	Description      string            `json:"description"`
	ExecutableSHA256 string            `json:"executable_sha256,omitempty"`
	ExecutableLength int64             `json:"executable_length,omitempty"`
	Executable       string            `json:"executable"`
	Arguments        []string          `json:"arguments"`
	Environment      map[string]string `json:"environment,omitempty"`
	Account          string            `json:"account"`
}

func windowsServiceName(kind, instance string) string {
	base := windowsServiceBaseNameForKind(kind)
	if base == "" || instance == "" {
		return base
	}
	return base + "-" + instance
}

func windowsServiceBaseNameForKind(kind string) string {
	switch kind {
	case CarrierKind:
		return "PaperboatCarrier"
	case SessionOwnerKind:
		return "PaperboatSessionOwner"
	case HostdKind:
		return "PaperboatHostd"
	case UpdaterKind:
		return "PaperboatUpdated"
	case HostKind:
		return "PaperboatHost"
	case ConfigKind:
		return "PaperboatRuntimeConfig"
	case DaemonKind:
		return "PaperboatLocalDaemon"
	case WorkerKind:
		return "PaperboatRuntime"
	default:
		return ""
	}
}

func safeWindowsServiceKind(kind, instance string) bool {
	if kind == CarrierKind {
		// instance is "<account instance>-<generation>": the suffix of WindowsCarrierName.
		_, _, valid := windowsCarrierNameParts("PaperboatCarrier-" + instance)
		return valid
	}
	if kind == HostdKind {
		_, _, valid := windowsHostdNameParts("PaperboatHostd-" + instance)
		return valid
	}
	if kind == SessionOwnerKind {
		_, _, valid := sessionOwnerNameParts("PaperboatSessionOwner-" + instance)
		return valid
	}
	if windowsServiceBaseNameForKind(kind) == "" {
		return false
	}
	if instance == "" {
		return true
	}
	if len(instance) > windowsServiceInstanceMax || instance != strings.TrimSpace(instance) {
		return false
	}
	for _, character := range instance {
		if character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}

func windowsServiceNameFromDefinitionPath(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".json" {
		return "", ErrInvalidDefinition
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if windowsServiceBaseNameFromName(name) == "" {
		return "", ErrInvalidDefinition
	}
	return name, nil
}

// windowsServiceBaseNameFromName accepts the fixed production names and the
// same names with one bounded instance suffix. It deliberately does not
// accept arbitrary SCM names, even when they happen to live under the
// Paperboat declaration directory.
func windowsServiceBaseNameFromName(name string) string {
	if _, _, valid := sessionOwnerNameParts(name); valid {
		return "PaperboatSessionOwner"
	}
	for _, base := range []string{
		"PaperboatCarrier", "PaperboatHostd", "PaperboatUpdated", "PaperboatHost",
		"PaperboatRuntimeConfig", "PaperboatLocalDaemon", "PaperboatRuntime",
	} {
		if strings.EqualFold(name, base) {
			if base == "PaperboatCarrier" {
				return ""
			}
			return base
		}
		prefix := base + "-"
		if len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			instance := name[len(prefix):]
			if safeWindowsServiceKind(windowsServiceKindForBaseName(base), instance) {
				return base
			}
		}
	}
	return ""
}

func windowsServiceKindForBaseName(base string) string {
	switch base {
	case "PaperboatCarrier":
		return CarrierKind
	case "PaperboatSessionOwner":
		return SessionOwnerKind
	case "PaperboatHostd":
		return HostdKind
	case "PaperboatUpdated":
		return UpdaterKind
	case "PaperboatHost":
		return HostKind
	case "PaperboatRuntimeConfig":
		return ConfigKind
	case "PaperboatLocalDaemon":
		return DaemonKind
	default:
		return WorkerKind
	}
}

var windowsServiceProbe = probeWindowsService

func probeWindowsService(name string) (owned bool, resultErr error) {
	manager, err := mgr.Connect()
	if err != nil {
		return false, err
	}
	defer func() { resultErr = errors.Join(resultErr, manager.Disconnect()) }()
	service, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return false, nil
	}
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if err := service.Close(); err != nil {
		return true, err
	}
	return true, nil
}

func validateWindowsDirectoryNoReparse(path string) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return ErrInvalidDefinition
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	return nil
}

func validateWindowsAncestorDirectories(path string, allowMissingTail bool) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	current := filepath.Dir(filepath.Clean(path))
	for {
		err := validateWindowsDirectoryNoReparse(current)
		if errors.Is(err, os.ErrNotExist) && allowMissingTail {
			parent := filepath.Dir(current)
			if parent == current {
				return nil
			}
			current = parent
			continue
		}
		if err != nil {
			return err
		}
		parent := filepath.Dir(current)
		if parent == current {
			return nil
		}
		current = parent
	}
}

func validateWindowsRegularFileNoReparse(path string, allowMissing bool) error {
	if !filepath.IsAbs(path) {
		return ErrInvalidDefinition
	}
	if err := validateWindowsAncestorDirectories(path, allowMissing); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return errors.Join(ErrInvalidDefinition, err)
		}
		return err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.Join(ErrInvalidDefinition, err)
	}
	return nil
}

func safeExecutableWindows(path string) error {
	return validateWindowsExecutable(path, false)
}

func validateWindowsExecutable(path string, allowMissing bool) error {
	if !filepath.IsAbs(path) || !strings.EqualFold(filepath.Ext(path), ".exe") {
		return ErrInvalidDefinition
	}
	return validateWindowsRegularFileNoReparse(path, allowMissing)
}

func renderWindowsService(config Config) ([]byte, error) {
	name := windowsConfiguredServiceName(config)
	if validateCarrierConfig(config) != nil || validateSessionOwnerConfig(config) != nil || name == "" || config.Kind != SessionOwnerKind && config.Kind != CarrierKind && config.Kind != HostdKind && !safeWindowsServiceKind(config.Kind, config.Instance) {
		return nil, ErrInvalidDefinition
	}
	displayName, description := windowsServiceLabels(config.Kind)
	definition := windowsServiceDefinition{
		Schema: "paperboat.windows-service/v1", Name: name,
		DisplayName: displayName, Description: description, Executable: config.Executable,
		Arguments: append([]string(nil), config.Arguments...), Environment: copyEnvironment(config.Environment),
		Account: config.User,
	}
	if config.Instance != "" && (config.Kind == HostdKind || config.Kind == UpdaterKind || config.Kind == DaemonKind || config.Kind == SessionOwnerKind || config.Kind == CarrierKind) {
		length, sum, err := installsource.Digest(config.Executable)
		if err == nil {
			if length > 256<<20 {
				return nil, ErrInvalidDefinition
			}
			definition.ExecutableSHA256, definition.ExecutableLength = sum, length
			if config.ExecutableSHA256 != "" && (sum != config.ExecutableSHA256 || length != config.ExecutableLength) {
				return nil, ErrInvalidDefinition
			}
		} else if config.ExecutableSHA256 != "" || !errors.Is(err, os.ErrNotExist) {
			if errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			return nil, ErrInvalidDefinition
		}
	}
	return json.MarshalIndent(definition, "", "  ")
}

// WindowsController registers services directly with the Service Control
// Manager. The declaration is parsed strictly from the file written by the
// installer; callers cannot pass an arbitrary executable through Apply.
type WindowsController struct{}

func windowsNativeOperationContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		return nil, nil, ErrLifecycleInvalid
	}
	operationCtx, cancel := context.WithTimeout(ctx, windowsServiceOperationTimeout)
	return operationCtx, cancel, nil
}

// Inspect reports the SCM registration and process state for the exact
// declaration path. A registered service without its declaration is returned
// as native state so NativeTransactionalComponent can fail closed with an
// uncertain outcome instead of treating the orphan as absent.
func (WindowsController) Inspect(ctx context.Context, definitionPath string) (NativeControllerStatus, error) {
	operationCtx, cancel, err := windowsNativeOperationContext(ctx)
	if err != nil {
		return NativeControllerStatus{}, err
	}
	defer cancel()
	_ = operationCtx
	name, err := windowsServiceNameFromDefinitionPath(definitionPath)
	if err != nil {
		return NativeControllerStatus{}, err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return NativeControllerStatus{}, err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return NativeControllerStatus{}, nil
	}
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return NativeControllerStatus{Registered: true}, nil
	}
	if err != nil {
		return NativeControllerStatus{}, err
	}
	defer service.Close()
	// Read and validate the declaration only after SCM proves the service
	// exists. On a genuinely clean machine the declaration directory itself is
	// absent, which is an ordinary empty state rather than an invalid path.
	definition, definitionErr := readWindowsServiceDefinitionForRemoval(definitionPath)
	if definitionErr != nil {
		return NativeControllerStatus{}, definitionErr
	}
	config, err := service.Config()
	if err != nil {
		return NativeControllerStatus{}, err
	}
	if !windowsServiceConfigurationOwnsDefinition(config, definition) {
		return NativeControllerStatus{}, ErrInvalidDefinition
	}
	status, err := service.Query()
	if err != nil {
		return NativeControllerStatus{}, err
	}
	running := status.State == svc.Running
	return NativeControllerStatus{
		Registered: true,
		Enabled:    config.StartType == mgr.StartAutomatic,
		Running:    running,
		Ready:      running,
	}, nil
}

// Enable registers or updates the exact declaration as an automatic
// LocalSystem service but does not start it. Separating enablement from Start
// lets LifecycleManager journal and roll back each phase independently.
func (WindowsController) Enable(ctx context.Context, definitionPath string) (resultErr error) {
	operationCtx, cancel, err := windowsNativeOperationContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	definition, err := readWindowsServiceDefinition(definitionPath)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, manager.Disconnect()) }()
	service, err := manager.OpenService(definition.Name)
	existing := err == nil
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		service, err = manager.CreateService(definition.Name, definition.Executable, windowsServiceManagerConfig(definition), definition.Arguments...)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, service.Close()) }()
	if existing {
		config, configErr := service.Config()
		if configErr != nil {
			return configErr
		}
		updated, err := windowsServiceConfigForDefinition(config, definition)
		if err != nil {
			return err
		}
		if err := service.UpdateConfig(updated); err != nil {
			return err
		}
	}
	if err := configureWindowsServiceRecovery(service, definition.Name); err != nil {
		return err
	}
	// A successful Enable must have an automatic start declaration. Querying it
	// before returning catches SCM accepting an incomplete UpdateConfig.
	config, err := service.Config()
	if err != nil {
		return err
	}
	if config.StartType != mgr.StartAutomatic || !windowsServiceConfigurationOwnsDefinition(config, definition) {
		return ErrInvalidDefinition
	}
	_ = operationCtx // keeps all future SCM calls on the bounded operation context contract.
	return nil
}

// windowsServiceConfigForDefinition is the owned transition boundary used by
// lifecycle rollback. An SCM entry may still contain the just-failed new
// declaration, so exact equality with the old declaration is not sufficient.
// A transition is accepted only for the fixed Paperboat executable, expected
// role argument, LocalSystem account, and service SID policy; a same-name
// foreign registration cannot be adopted.
func windowsServiceConfigForDefinition(current mgr.Config, definition windowsServiceDefinition) (mgr.Config, error) {
	if !windowsServiceConfigurationOwnsDefinition(current, definition) && !windowsServiceConfigurationTrustedForTransition(current, definition) {
		return mgr.Config{}, ErrInvalidDefinition
	}
	current.BinaryPathName = windows.ComposeCommandLine(append([]string{definition.Executable}, definition.Arguments...))
	current.DisplayName = definition.DisplayName
	current.Description = definition.Description
	current.StartType = mgr.StartAutomatic
	current.ErrorControl = mgr.ErrorNormal
	current.ServiceStartName = "LocalSystem"
	if windowsServiceUsesSID(definition.Name) {
		current.SidType = windows.SERVICE_SID_TYPE_UNRESTRICTED
	}
	return current, nil
}

func windowsServiceConfigurationTrustedForTransition(config mgr.Config, definition windowsServiceDefinition) bool {
	if !isWindowsSystemAccount(config.ServiceStartName) || !windowsServiceUsesSID(definition.Name) || config.SidType != windows.SERVICE_SID_TYPE_UNRESTRICTED {
		return false
	}
	arguments, err := windows.DecomposeCommandLine(config.BinaryPathName)
	instance := windowsServiceInstanceFromName(definition.Name)
	if err != nil || len(arguments) < 2 || !windowsServiceArgumentsMatch(definition.Name, arguments[1:]) {
		return false
	}
	layout, err := windowsLayoutForInstance(instance)
	if err != nil || !windowsServiceExecutableOwned(layout, filepath.Clean(arguments[0])) {
		return false
	}
	wantArgument := windowsServiceRoleArgument(definition.Name)
	return wantArgument != "" && arguments[2] == wantArgument
}

func windowsServiceInstanceFromName(name string) string {
	if instance, _, valid := sessionOwnerNameParts(name); valid {
		return instance
	}
	if instance, _, valid := windowsCarrierNameParts(name); valid {
		return instance
	}
	if instance, _, valid := windowsHostdNameParts(name); valid {
		return instance
	}
	base := windowsServiceBaseNameFromName(name)
	if base == "" || len(name) <= len(base)+1 || name[len(base)] != '-' {
		return ""
	}
	return name[len(base)+1:]
}

func windowsLayoutForInstance(instance string) (Layout, error) {
	if len(instance) != 25 || instance[0] != 'u' {
		return Layout{}, ErrInvalidDefinition
	}
	for _, c := range instance[1:] {
		if c < '0' || c > '9' && c < 'a' || c > 'f' {
			return Layout{}, ErrInvalidDefinition
		}
	}
	layout, err := DefaultLayout("windows")
	if err != nil {
		return Layout{}, err
	}
	layout.Instance = instance
	layout.InstallRoot = windowsPathJoin(layout.InstallRoot, "users", instance)
	layout.ReleasesRoot = windowsPathJoin(layout.InstallRoot, "releases")
	layout.Binary = windowsPathJoin(layout.InstallRoot, "bin", "pb.exe")
	layout.BinaryRollback = windowsPathJoin(layout.ReleasesRoot, "pb.rollback.exe")
	layout.BinaryStaged = windowsPathJoin(layout.ReleasesRoot, "pb.staged.exe")
	layout.UpdateStateRoot = windowsPathJoin(layout.UpdateStateRoot, "users", instance)
	layout.HostdSocket += "-" + instance
	return layout, layout.Validate()
}

func windowsServiceRoleArgument(name string) string {
	base := windowsServiceBaseNameFromName(name)
	return map[string]string{
		"PaperboatCarrier":       "__runtime-carrier",
		"PaperboatSessionOwner":  "__runtime-session-owner",
		"PaperboatHostd":         "__runtime-hostd",
		"PaperboatUpdated":       "__runtime-updated",
		"PaperboatLocalDaemon":   "__runtime-local-daemon",
		"PaperboatHost":          "__runtime-host-service",
		"PaperboatRuntimeConfig": "__runtime-config",
	}[base]
}

func (WindowsController) Disable(ctx context.Context, definitionPath string) (resultErr error) {
	operationCtx, cancel, err := windowsNativeOperationContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	name, err := windowsServiceNameFromDefinitionPath(definitionPath)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, manager.Disconnect()) }()
	service, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, service.Close()) }()
	definition, err := readWindowsServiceDefinitionForRemoval(definitionPath)
	if err != nil {
		return err
	}
	config, err := service.Config()
	if err != nil {
		return err
	}
	updated, err := windowsServiceConfigForDefinition(config, definition)
	if err != nil {
		return err
	}
	updated.StartType = mgr.StartDisabled
	if err := service.UpdateConfig(updated); err != nil {
		return err
	}
	if operationCtx.Err() != nil {
		return operationCtx.Err()
	}
	return nil
}

func (WindowsController) Start(ctx context.Context, definitionPath string) error {
	operationCtx, cancel, err := windowsNativeOperationContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	definition, err := readWindowsServiceDefinition(definitionPath)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(definition.Name)
	if err != nil {
		return err
	}
	defer service.Close()
	config, err := service.Config()
	if err != nil {
		return err
	}
	if !windowsServiceConfigurationOwnsDefinition(config, definition) || config.StartType == mgr.StartDisabled {
		return ErrInvalidDefinition
	}
	if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) && !errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) {
		return err
	}
	return waitWindowsService(operationCtx, service, svc.Running)
}

func (WindowsController) Stop(ctx context.Context, definitionPath string) error {
	operationCtx, cancel, err := windowsNativeOperationContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	name, err := windowsServiceNameFromDefinitionPath(definitionPath)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer manager.Disconnect()
	service, err := manager.OpenService(name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if err != nil {
		return err
	}
	defer service.Close()
	definition, err := readWindowsServiceDefinitionForRemoval(definitionPath)
	if err != nil {
		return err
	}
	config, err := service.Config()
	if err != nil {
		return err
	}
	if !windowsServiceConfigurationOwnsDefinition(config, definition) {
		return ErrInvalidDefinition
	}
	return stopWindowsService(operationCtx, service)
}

func windowsServiceManagerConfig(definition windowsServiceDefinition) mgr.Config {
	config := mgr.Config{
		ServiceType: windows.SERVICE_WIN32_OWN_PROCESS,
		StartType:   mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal,
		DisplayName: definition.DisplayName, Description: definition.Description,
		ServiceStartName: "LocalSystem",
	}
	if windowsServiceUsesSID(definition.Name) {
		config.SidType = windows.SERVICE_SID_TYPE_UNRESTRICTED
	}
	return config
}

func windowsServiceUsesSID(name string) bool {
	base := windowsServiceBaseNameFromName(name)
	return base == "PaperboatCarrier" || base == "PaperboatSessionOwner" || base == "PaperboatHostd" || base == "PaperboatUpdated" || base == "PaperboatLocalDaemon" || base == "PaperboatRuntimeConfig"
}

func configureWindowsServiceRecovery(service *mgr.Service, name string) error {
	if service == nil {
		return ErrInvalidDefinition
	}
	if !windowsServiceUsesSID(name) {
		return nil
	}
	if err := service.SetRecoveryActions(windowsRecoveryActions(name), WindowsRecoveryResetSeconds); err != nil {
		return err
	}
	return service.SetRecoveryActionsOnNonCrashFailures(true)
}

// WindowsRecoveryActions is the SCM restart ladder Paperboat configures on the named service; the updater checks an
// installed service against it before staging an update.
func WindowsRecoveryActions(name string) []mgr.RecoveryAction { return windowsRecoveryActions(name) }

// windowsRecoveryActions is the SCM restart ladder. hostd exits on purpose to switch modes for `pb service stop` and
// `pb service start` (a stop and a start within the reset window are two "failures"), so its first two restarts are
// 1 s instead of 5 s; a crash loop still backs off to 15 s, then a minute.
func windowsRecoveryActions(name string) []mgr.RecoveryAction {
	if windowsServiceBaseNameFromName(name) == "PaperboatHostd" {
		return []mgr.RecoveryAction{
			{Type: mgr.ServiceRestart, Delay: time.Second},
			{Type: mgr.ServiceRestart, Delay: time.Second},
			{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
			{Type: mgr.ServiceRestart, Delay: time.Minute},
		}
	}
	return []mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
		{Type: mgr.ServiceRestart, Delay: time.Minute},
	}
}

// WindowsRecoveryResetSeconds is how long a Paperboat service must run without failing before SCM starts its
// recovery actions from the first again. A day-long window made a few crashes spread over a day use up a policy
// that ends in NoAction (OpenSSH), leaving the service stopped. Prior art: tailscale
// cmd/tailscaled/install_windows.go resetPeriodSecs = 60.
const WindowsRecoveryResetSeconds = 60

func (WindowsController) Apply(ctx context.Context, definitionPath string, upgrading bool) (resultErr error) {
	definition, err := readWindowsServiceDefinition(definitionPath)
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	operationCtx, cancel := context.WithTimeout(ctx, windowsServiceOperationTimeout)
	defer cancel()
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() {
		if disconnectErr := manager.Disconnect(); disconnectErr != nil {
			resultErr = errors.Join(resultErr, disconnectErr)
		}
	}()
	service, err := manager.OpenService(definition.Name)
	existing := err == nil
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		config := mgr.Config{
			DisplayName: definition.DisplayName, Description: definition.Description,
			StartType: mgr.StartAutomatic, ErrorControl: mgr.ErrorNormal,
			// LocalSystem is deliberate for the privileged service boundary.
			// hostd obtains the enrolled interactive token before creating a
			// user workload, so workloads never run as SYSTEM.
			ServiceStartName: "LocalSystem",
		}
		if windowsServiceUsesSID(definition.Name) {
			config.SidType = windows.SERVICE_SID_TYPE_UNRESTRICTED
		}
		service, err = manager.CreateService(definition.Name, definition.Executable, config, definition.Arguments...)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	defer func() {
		if closeErr := service.Close(); closeErr != nil {
			resultErr = errors.Join(resultErr, closeErr)
		}
	}()
	if existing {
		current, configErr := service.Config()
		if configErr != nil {
			return configErr
		}
		// Never adopt a same-name registration until its current SCM
		// declaration proves Paperboat ownership. This path is used by the
		// standalone Installer.Install compatibility boundary, so the same
		// collision refusal as Enable is required here too.
		current, err = windowsServiceConfigForDefinition(current, definition)
		if err != nil {
			return err
		}
		if err := service.UpdateConfig(current); err != nil {
			return err
		}
		if upgrading {
			if err := stopWindowsService(operationCtx, service); err != nil {
				return err
			}
		}
	}
	// Owner-scoped workloads run behind a privileged token bridge. If the enrolled owner logs off or the child
	// fails, SCM retries the bridge with bounded backoff instead of leaving a LocalSystem workload behind.
	if err := configureWindowsServiceRecovery(service, definition.Name); err != nil {
		return err
	}
	if windowsServiceUsesSID(definition.Name) {
		installed, configErr := service.Config()
		wantPath := windows.ComposeCommandLine(append([]string{definition.Executable}, definition.Arguments...))
		validIdentity := configErr == nil && strings.EqualFold(installed.BinaryPathName, wantPath) && strings.EqualFold(installed.ServiceStartName, "LocalSystem") && installed.StartType == mgr.StartAutomatic && installed.ErrorControl == mgr.ErrorNormal
		validIdentity = validIdentity && installed.SidType == windows.SERVICE_SID_TYPE_UNRESTRICTED
		if !validIdentity {
			return errors.Join(ErrInvalidDefinition, configErr)
		}
	}
	if err := service.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) && !errors.Is(err, windows.ERROR_SERVICE_REQUEST_TIMEOUT) {
		return err
	}
	// SCM can return ERROR_SERVICE_REQUEST_TIMEOUT while the service process is
	// already registered and still completing its bounded startup. Querying the
	// authoritative state avoids reporting a failed install when SCM transitions
	// the same process to Running moments later.
	// Only session owners: hostd and carrier generations are disabled after the replacement commits (KeepDisabled),
	// since the install's readiness gates inspect them first.
	if err := waitWindowsService(operationCtx, service, svc.Running); err != nil || existing {
		return err
	}
	if _, _, owner := sessionOwnerNameParts(definition.Name); !owner {
		return nil
	}
	return KeepWindowsGenerationDisabled(manager, service, definition.Name)
}

// KeepWindowsGenerationDisabled sets a just created and started generation service (<role>-<instance>-<generation>)
// Disabled when another generation of the same role and instance is Disabled: the owner's choice outlives an update
// (update matrix S10). It runs after the start because SCM refuses to start a Disabled service.
func KeepWindowsGenerationDisabled(manager *mgr.Mgr, created *mgr.Service, name string) error {
	parts := strings.Split(name, "-")
	if len(parts) != 3 {
		return nil
	}
	prefix := strings.ToLower(parts[0] + "-" + parts[1] + "-")
	names, err := manager.ListServices()
	if err != nil {
		return err
	}
	for _, other := range names {
		if !strings.HasPrefix(strings.ToLower(other), prefix) || strings.EqualFold(other, name) {
			continue
		}
		sibling, err := manager.OpenService(other)
		if err != nil {
			continue
		}
		config, err := sibling.Config()
		_ = sibling.Close()
		if err != nil || config.StartType != mgr.StartDisabled {
			continue
		}
		current, err := created.Config()
		if err != nil {
			return err
		}
		current.StartType = mgr.StartDisabled
		return created.UpdateConfig(current)
	}
	return nil
}

func (WindowsController) Remove(ctx context.Context, definitionPath string) (resultErr error) {
	definition, err := readWindowsServiceDefinitionForRemoval(definitionPath)
	if errors.Is(err, os.ErrNotExist) {
		name, nameErr := windowsServiceNameFromDefinitionPath(definitionPath)
		if nameErr != nil {
			return nameErr
		}
		exists, probeErr := windowsServiceProbe(name)
		if probeErr != nil {
			return probeErr
		}
		if exists {
			return fmt.Errorf("%w: %w: %q", ErrInvalidDefinition, ErrUndeclaredService, name)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	deleteCtx, cancel := context.WithTimeout(ctx, windowsServiceDeleteTimeout)
	defer cancel()
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() {
		if manager != nil {
			resultErr = errors.Join(resultErr, manager.Disconnect())
		}
	}()
	service, err := manager.OpenService(definition.Name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
		return nil
	}
	if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		var serviceCloseErr error
		if service != nil {
			serviceCloseErr = service.Close()
		}
		disconnectErr := manager.Disconnect()
		manager = nil
		return errors.Join(serviceCloseErr, disconnectErr, waitWindowsServiceDeletion(deleteCtx, definition.Name))
	}
	if err != nil {
		return err
	}
	defer func() {
		if service != nil {
			resultErr = errors.Join(resultErr, service.Close())
		}
	}()
	config, configErr := service.Config()
	if configErr != nil {
		return configErr
	}
	if !windowsServiceConfigurationOwnsDefinition(config, definition) {
		return ErrInvalidDefinition
	}
	if err := stopWindowsService(deleteCtx, service); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return err
	}
	if err := service.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return err
	}
	if err := service.Close(); err != nil {
		return err
	}
	service = nil
	disconnectErr := manager.Disconnect()
	manager = nil
	return errors.Join(disconnectErr, waitWindowsServiceDeletion(deleteCtx, definition.Name))
}

// RemoveSelf removes the service whose own process calls it. Remove stops first and deletes after, which the
// caller would not live to do. DeleteService only marks a running service and the service manager removes it
// once its process has ended, so the mark and the declaration go first and the stop, which ends the caller, is
// sent last and not waited for. A stop the service was asked for starts no failure action.
func (WindowsController) RemoveSelf(ctx context.Context, definitionPath string) (resultErr error) {
	if ctx == nil {
		return ErrLifecycleInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	definition, err := readWindowsServiceDefinitionForRemoval(definitionPath)
	if err != nil {
		return err
	}
	manager, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, manager.Disconnect()) }()
	service, err := manager.OpenService(definition.Name)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, service.Close()) }()
	config, err := service.Config()
	if err != nil {
		return err
	}
	if !windowsServiceConfigurationOwnsDefinition(config, definition) {
		return ErrInvalidDefinition
	}
	if err := service.Delete(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return err
	}
	if err := os.Remove(definitionPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if _, err := service.Control(svc.Stop); err != nil && !errors.Is(err, windows.ERROR_SERVICE_NOT_ACTIVE) {
		return err
	}
	return nil
}

func readWindowsServiceDefinition(path string) (windowsServiceDefinition, error) {
	return readWindowsServiceDefinitionWithExecutablePolicy(path, false)
}

func readWindowsServiceDefinitionForRemoval(path string) (windowsServiceDefinition, error) {
	return readWindowsServiceDefinitionWithExecutablePolicy(path, true)
}

func readWindowsServiceDefinitionWithExecutablePolicy(path string, allowMissingExecutable bool) (windowsServiceDefinition, error) {
	if !filepath.IsAbs(path) || filepath.Ext(path) != ".json" {
		return windowsServiceDefinition{}, ErrInvalidDefinition
	}
	if err := validateWindowsRegularFileNoReparse(path, false); err != nil {
		return windowsServiceDefinition{}, err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return windowsServiceDefinition{}, err
	}
	if len(body) > 64<<10 {
		return windowsServiceDefinition{}, ErrInvalidDefinition
	}
	var definition windowsServiceDefinition
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	expectedName, nameErr := windowsServiceNameFromDefinitionPath(path)
	decodeErr := decoder.Decode(&definition)
	var extra any
	trailingErr := decoder.Decode(&extra)
	executableErr := validateWindowsExecutable(definition.Executable, allowMissingExecutable)
	if decodeErr != nil || trailingErr != io.EOF || nameErr != nil || !strings.EqualFold(definition.Name, expectedName) || definition.Schema != "paperboat.windows-service/v1" || definition.Name == "" || executableErr != nil || len(definition.Arguments) == 0 || !safeValues(definition.Arguments) || !safeEnvironment(definition.Environment) {
		return windowsServiceDefinition{}, ErrInvalidDefinition
	}
	if instance := windowsServiceInstanceFromName(definition.Name); instance != "" {
		layout, layoutErr := windowsLayoutForInstance(instance)
		role := windowsServiceRoleArgument(definition.Name)
		if layoutErr != nil || !windowsServiceExecutableOwned(layout, definition.Executable) || role == "" || !windowsServiceArgumentsMatch(definition.Name, definition.Arguments) {
			return windowsServiceDefinition{}, ErrInvalidDefinition
		}
	}
	return definition, nil
}

func windowsServiceConfigurationOwnsDefinition(config mgr.Config, definition windowsServiceDefinition) bool {
	wantPath := windows.ComposeCommandLine(append([]string{definition.Executable}, definition.Arguments...))
	return strings.EqualFold(config.BinaryPathName, wantPath) && isWindowsSystemAccount(config.ServiceStartName)
}

func isWindowsSystemAccount(value string) bool {
	value = strings.TrimSpace(value)
	return strings.EqualFold(value, "SYSTEM") || strings.EqualFold(value, "LocalSystem") || strings.EqualFold(value, `NT AUTHORITY\SYSTEM`)
}

func waitWindowsServiceDeletion(ctx context.Context, name string) error {
	if ctx == nil {
		return ErrLifecycleInvalid
	}
	return pollWindowsServiceDeletion(ctx, windowsServiceDeleteTimeout, windowsServiceDeleteDelay, func() (resultErr error) {
		manager, err := mgr.Connect()
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, manager.Disconnect()) }()
		service, err := manager.OpenService(name)
		if err != nil {
			return err
		}
		return service.Close()
	})
}

func pollWindowsServiceDeletion(ctx context.Context, timeout, delay time.Duration, probe func() error) error {
	if ctx == nil {
		return ErrLifecycleInvalid
	}
	if timeout <= 0 || delay <= 0 || probe == nil {
		return ErrInvalidDefinition
	}
	deadlineCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wait := func(duration time.Duration) error {
		timer := time.NewTimer(duration)
		defer timer.Stop()
		select {
		case <-deadlineCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return deadlineCtx.Err()
		case <-timer.C:
			return nil
		}
	}
	if err := wait(delay); err != nil {
		return err
	}
	for {
		err := probe()
		if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) {
			return nil
		}
		if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return err
		}
		if err := wait(delay); err != nil {
			return err
		}
	}
}

func exactWindowsPath(left, right string) bool {
	return filepath.IsAbs(left) && filepath.IsAbs(right) && filepath.Clean(left) == left && filepath.Clean(right) == right && strings.EqualFold(left, right)
}

func stopWindowsService(ctx context.Context, service *mgr.Service) error {
	if ctx == nil {
		return ErrLifecycleInvalid
	}
	operationCtx, cancel := context.WithTimeout(ctx, windowsServiceOperationTimeout)
	defer cancel()
	for {
		status, err := service.Query()
		if err != nil {
			return err
		}
		if status.State == svc.Stopped {
			return nil
		}
		if status.State != svc.StopPending {
			_, controlErr := service.Control(svc.Stop)
			if controlErr != nil && !errors.Is(controlErr, windows.ERROR_SERVICE_NOT_ACTIVE) &&
				!errors.Is(controlErr, windows.ERROR_SERVICE_CANNOT_ACCEPT_CTRL) &&
				!errors.Is(controlErr, windows.ERROR_SERVICE_REQUEST_TIMEOUT) {
				return controlErr
			}
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-operationCtx.Done():
			timer.Stop()
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return operationCtx.Err()
		case <-timer.C:
		}
	}
}

func waitWindowsService(ctx context.Context, service *mgr.Service, want svc.State) error {
	if ctx == nil {
		return ErrLifecycleInvalid
	}
	operationCtx, cancel := context.WithTimeout(ctx, windowsServiceOperationTimeout)
	defer cancel()
	for {
		status, err := service.Query()
		if err != nil {
			return err
		}
		if status.State == want {
			return nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-operationCtx.Done():
			timer.Stop()
			cause := operationCtx.Err()
			if ctx.Err() != nil {
				cause = ctx.Err()
			}
			return windowsServiceWaitError(service.Name, status.State, want, cause)
		case <-timer.C:
		}
	}
}

// windowsServiceWaitError names the service and the state it is stuck in: a bare deadline told Windows test machine's operator
// nothing about which of a generation's services never left StartPending.
func windowsServiceWaitError(name string, have, want svc.State, cause error) error {
	return fmt.Errorf("Windows service %s is still %s, not %s (check it with: sc.exe queryex %s): %w",
		name, windowsServiceStateText(have), windowsServiceStateText(want), name, cause)
}

func windowsServiceStateText(state svc.State) string {
	switch state {
	case svc.Stopped:
		return "stopped"
	case svc.StartPending:
		return "start pending"
	case svc.StopPending:
		return "stop pending"
	case svc.Running:
		return "running"
	case svc.ContinuePending:
		return "continue pending"
	case svc.PausePending:
		return "pause pending"
	case svc.Paused:
		return "paused"
	}
	return fmt.Sprintf("in state %d", state)
}

var (
	_ Controller                = WindowsController{}
	_ NativeLifecycleController = WindowsController{}
)

func (d windowsServiceDefinition) String() string {
	return fmt.Sprintf("%s (%s)", d.Name, d.Executable)
}

func windowsServiceExecutableOwned(layout Layout, path string) bool {
	if exactWindowsPath(path, layout.Binary) {
		return true
	}
	relative, err := filepath.Rel(filepath.Join(layout.ReleasesRoot, "versions"), path)
	parts := strings.Split(relative, string(filepath.Separator))
	return err == nil && len(parts) == 2 && parts[0] != "." && parts[0] != ".." && len(parts[0]) <= 128 && !strings.ContainsAny(parts[0], `:*?"<>|`+"\x00\r\n") && strings.EqualFold(parts[1], "pb.exe")
}

func windowsServiceArgumentsMatch(name string, arguments []string) bool {
	instance := windowsServiceInstanceFromName(name)
	role := windowsServiceRoleArgument(name)
	want := []string{"daemon", role, "--instance", instance}
	if _, generation, valid := sessionOwnerNameParts(name); valid {
		want = []string{"daemon", role, "--generation", generation, "--instance", instance}
	}
	if _, generation, valid := windowsCarrierNameParts(name); valid {
		want = []string{"daemon", role, "--instance", instance, "--generation", generation}
	}
	if _, generation, valid := windowsHostdNameParts(name); valid {
		want = []string{"daemon", role, "--instance", instance, "--generation", generation}
	}
	if role == "" || len(arguments) != len(want) {
		return false
	}
	for i := range want {
		if arguments[i] != want[i] {
			return false
		}
	}
	return true
}

// stopped: systemd units do not exist on Windows.
func (SystemdController) stopped(context.Context) bool { return false }
