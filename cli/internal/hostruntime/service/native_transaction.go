package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
)

const maxNativeServiceDefinitionSize = 128 << 10

// nativeServiceOperationTimeout matches systemd's DefaultTimeoutStartSec (90 s).
// At 30 s, systemctl was killed while the test host update service was still
// starting (34.7 s with the SD card busy) and the whole update failed.
const nativeServiceOperationTimeout = 90 * time.Second

func nativeServiceContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		return nil, nil, ErrLifecycleInvalid
	}
	operationCtx, cancel := context.WithTimeout(ctx, nativeServiceOperationTimeout)
	return operationCtx, cancel, nil
}

type NativeControllerStatus struct {
	Registered bool
	Enabled    bool
	Running    bool
	Ready      bool
}

// NativeLifecycleController exposes only native service-manager operations.
// Readiness must mean the manager observed the service-specific ready state,
// not merely that a process exists.
type NativeLifecycleController interface {
	Controller
	Inspect(context.Context, string) (NativeControllerStatus, error)
	Enable(context.Context, string) error
	Disable(context.Context, string) error
	Start(context.Context, string) error
	Stop(context.Context, string) error
}

type NativeTransactionalComponentConfig struct {
	Installer  *Installer
	Controller NativeLifecycleController
	// Probe optionally strengthens manager readiness with an application-level
	// bounded health check, such as the hostd authenticated local endpoint.
	Probe func(context.Context) error
	// RunWhenEnabled restores an enabled component as running even when the baseline saw it stopped. The updater
	// has no enabled-but-stopped state: a baseline captured while systemd was between its restarts (it exits on
	// purpose to reread a recovered installation) recorded it stopped, and every rollback then left it stopped
	// (G-25 Linux #3: `pb update status` said updater_restarting until a reinstall).
	RunWhenEnabled bool
}

type NativeTransactionalComponent struct {
	installer  *Installer
	controller NativeLifecycleController
	probe      func(context.Context) error
	id         string
	// runWhenEnabled: see NativeTransactionalComponentConfig.RunWhenEnabled.
	runWhenEnabled bool
}

func NewNativeTransactionalComponent(config NativeTransactionalComponentConfig) (*NativeTransactionalComponent, error) {
	if config.Installer == nil || config.Controller == nil || !safeLifecycleID(config.Installer.config.Kind) {
		return nil, ErrLifecycleInvalid
	}
	// Keep install/rollback and inspect/start/stop on one exact native manager
	// implementation even when a caller constructed the installer earlier.
	config.Installer.config.Controller = config.Controller
	return &NativeTransactionalComponent{installer: config.Installer, controller: config.Controller, probe: config.Probe, id: config.Installer.config.Kind, runWhenEnabled: config.RunWhenEnabled}, nil
}

func (c *NativeTransactionalComponent) ID() string { return c.id }

// RunsWhenEnabled reports a component Restore starts whenever it is enabled (RunWhenEnabled).
func (c *NativeTransactionalComponent) RunsWhenEnabled() bool { return c != nil && c.runWhenEnabled }

func (c *NativeTransactionalComponent) Inspect(ctx context.Context) (NativeComponentStatus, error) {
	if c == nil || ctx == nil {
		return NativeComponentStatus{}, ErrLifecycleInvalid
	}
	state, err := c.controller.Inspect(ctx, c.installer.definitionPath)
	if err != nil {
		return NativeComponentStatus{}, err
	}
	definition, err := readNativeDefinition(c.installer.definitionPath)
	if errors.Is(err, os.ErrNotExist) {
		if state.Registered || state.Enabled || state.Running || state.Ready {
			return NativeComponentStatus{}, ErrLifecycleUncertain
		}
		return NativeComponentStatus{ID: c.id}, nil
	}
	if err != nil {
		return NativeComponentStatus{}, err
	}
	return NativeComponentStatus{
		ID: c.id, Installed: true, Enabled: state.Enabled,
		Running: state.Running, Ready: state.Ready, Definition: definition,
	}, nil
}

func (c *NativeTransactionalComponent) Install(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLifecycleInvalid
	}
	// Keep declaration publication, enablement, and process start as separate
	// transaction phases. Installer.Install intentionally retains its legacy
	// activate-on-first-install behavior for standalone callers, while the
	// lifecycle component must be able to roll back each phase independently.
	if _, _, err := c.installer.writeDefinition(ctx); err != nil {
		return err
	}
	return c.controller.Enable(ctx, c.installer.definitionPath)
}

func (c *NativeTransactionalComponent) Start(ctx context.Context) error {
	return c.controller.Start(ctx, c.installer.definitionPath)
}

func (c *NativeTransactionalComponent) Repair(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLifecycleInvalid
	}
	definition, err := c.installer.render()
	if err != nil {
		return err
	}
	if err := c.installer.publishDefinitionBytes(definition); err != nil {
		return err
	}
	if err := c.controller.Enable(ctx, c.installer.definitionPath); err != nil {
		return err
	}
	return nil
}

func (c *NativeTransactionalComponent) Stop(ctx context.Context) error {
	return c.controller.Stop(ctx, c.installer.definitionPath)
}

// RemoveSelf uninstalls the component its caller runs as. Its stop ends the caller, so the declaration goes first:
// on systemd its boot links are dropped (disable keeps a running unit running), the unit file removed, then the
// loaded unit stopped; on launchd the plist is removed, then the job booted out by label. Tailscale's uninstall
// (~/ref/tailscale/cmd/tailscaled/install_darwin.go uninstallSystemDaemonDarwin) stops, then removes the plist, from
// outside the daemon; run from inside the service the removal comes first, so the stop that kills the caller is last.
// On Windows the service manager does it in one step (WindowsController.RemoveSelf).
func (c *NativeTransactionalComponent) RemoveSelf(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLifecycleInvalid
	}
	path := c.installer.definitionPath
	if remover, ok := c.controller.(nativeSelfRemover); ok {
		return remover.RemoveSelf(ctx, path)
	}
	if c.installer.config.Platform != "darwin" {
		if err := c.controller.Disable(ctx, path); err != nil {
			return err
		}
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncServiceDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return c.controller.Stop(ctx, path)
}

// nativeSelfRemover is a service manager with its own way to remove a running service from inside that service.
type nativeSelfRemover interface {
	RemoveSelf(ctx context.Context, definitionPath string) error
}

func (c *NativeTransactionalComponent) Uninstall(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLifecycleInvalid
	}
	return c.installer.Uninstall(ctx)
}

// CheckReadiness runs the component-specific application probe. Native
// service-manager state alone only proves that a process is running; the
// lifecycle transaction calls this after Start so a failed health endpoint
// triggers the same bounded rollback as any other phase failure.
func (c *NativeTransactionalComponent) CheckReadiness(ctx context.Context) error {
	if c == nil || ctx == nil {
		return ErrLifecycleInvalid
	}
	if c.probe == nil {
		return nil
	}
	operationCtx, cancel, err := nativeServiceContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	for {
		err = c.probe(operationCtx)
		if err == nil || !errors.Is(err, ErrLifecycleNotReady) {
			return err
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-operationCtx.Done():
			timer.Stop()
			return errors.Join(err, operationCtx.Err())
		case <-timer.C:
		}
	}
}

func (c *NativeTransactionalComponent) Restore(ctx context.Context, status NativeComponentStatus) error {
	if c == nil || ctx == nil || status.ID != c.id || !validComponentStatus(status) {
		return ErrLifecycleInvalid
	}
	if !status.Installed {
		return c.installer.Uninstall(ctx)
	}
	if err := c.installer.publishDefinitionBytes(status.Definition); err != nil {
		return err
	}
	if !status.Enabled && !status.Running {
		if err := c.controller.Disable(ctx, c.installer.definitionPath); err != nil {
			return err
		}
		return c.controller.Stop(ctx, c.installer.definitionPath)
	}
	// Windows refuses to start a Disabled service, so a disabled but running baseline is started enabled first.
	if err := c.controller.Enable(ctx, c.installer.definitionPath); err != nil {
		return err
	}
	if status.Running || c.runWhenEnabled {
		if err := c.controller.Start(ctx, c.installer.definitionPath); err != nil {
			return err
		}
	} else if err := c.controller.Stop(ctx, c.installer.definitionPath); err != nil {
		return err
	}
	if !status.Enabled {
		return c.controller.Disable(ctx, c.installer.definitionPath)
	}
	return nil
}

// KeepDisabled disables the component and leaves it running (LifecycleManager.KeepDisabled).
func (c *NativeTransactionalComponent) KeepDisabled(ctx context.Context) error {
	return c.controller.Disable(ctx, c.installer.definitionPath)
}

func readNativeDefinition(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 || info.Size() > maxNativeServiceDefinitionSize {
		return nil, ErrLifecycleInvalid
	}
	definition, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(definition) == 0 || len(definition) > maxNativeServiceDefinitionSize {
		return nil, ErrLifecycleInvalid
	}
	return definition, nil
}
