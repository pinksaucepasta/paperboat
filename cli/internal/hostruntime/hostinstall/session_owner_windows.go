//go:build windows

package hostinstall

import (
	"context"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"golang.org/x/sys/windows"
)

// WindowsSessionOwnerInstance names the one session-owner family of the system install.
const WindowsSessionOwnerInstance = systemInstance

// WindowsSessionOwnerCatalogRoot is the one directory the installer writes session-owner descriptors to and the
// session owners read them from.
func WindowsSessionOwnerCatalogRoot() string {
	return filepath.Join(WindowsProgramDataRoot(), "session-owners")
}

func init() { windowsopenssh.InstalledOwnerSID = installedWindowsOwnerSID }

// installedWindowsOwnerSID is the account of the protected runtime record, or "" while there is no record. A record
// that cannot be proven is an error, never "no owner".
func installedWindowsOwnerSID() (string, error) {
	config, err := readWindowsRuntimeConfig()
	if installNotExistOnly(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return "", err
	}
	if err := validateWindowsRuntimeSecurity(WindowsInstallConfigPath(), trustedOwner, windowsRuntimeCurrentFileDACL(config.OwnerSID), "config"); err != nil {
		return "", err
	}
	return config.OwnerSID, nil
}

// VerifyWindowsInstalledOwner refuses every account but the one this machine is installed for. The protected machine
// root names that account before the first service starts (the runtime record is written later in a fresh install);
// once a record exists it must name the same account, and the root is not rewritten for another one
// (refuseWindowsRootForAnotherOwner).
func VerifyWindowsInstalledOwner(ownerSID string) error {
	if !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	trustedOwner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	if err := validateWindowsRuntimeSecurity(WindowsProgramDataRoot(), trustedOwner, windowsRuntimeCurrentRootDACL(ownerSID), "root"); err != nil {
		return err
	}
	installed, err := installedWindowsOwnerSID()
	if err != nil {
		return err
	}
	if installed != "" && !strings.EqualFold(installed, ownerSID) {
		return ErrInvalidRequest
	}
	return nil
}

func sessionOwnerCatalog(request Request) (sessionowner.Catalog, string, error) {
	if !validSID(request.OwnerSID) {
		return sessionowner.Catalog{}, "", ErrInvalidRequest
	}
	return sessionowner.Catalog{Root: WindowsSessionOwnerCatalogRoot(), ConfigRoot: WindowsProgramDataRoot(), OwnerSID: request.OwnerSID, User: "Paperboat", Group: "Paperboat", Maximum: config.DefaultResources.MaxSessions + 1, Runner: service.ExecRunner{}}, systemInstance, nil
}
func NativeSessionOwnerConfig(ctx context.Context, request Request) (sessionowner.Catalog, sessionowner.Descriptor, error) {
	if ctx == nil {
		return sessionowner.Catalog{}, sessionowner.Descriptor{}, ErrInvalidRequest
	}
	allowed, err := checkAdministrator()
	if err != nil {
		return sessionowner.Catalog{}, sessionowner.Descriptor{}, err
	}
	if !allowed {
		return sessionowner.Catalog{}, sessionowner.Descriptor{}, ErrNotPrivileged
	}
	if err := ctx.Err(); err != nil {
		return sessionowner.Catalog{}, sessionowner.Descriptor{}, err
	}
	if request.Source.Validate() != nil || request.Source.Platform != "windows" || request.Source.Architecture != runtime.GOARCH {
		return sessionowner.Catalog{}, sessionowner.Descriptor{}, ErrInvalidRequest
	}
	c, instance, err := sessionOwnerCatalog(request)
	if err != nil {
		return c, sessionowner.Descriptor{}, err
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return c, sessionowner.Descriptor{}, err
	}
	pin, err := ensureWindowsPinnedRuntimeFrom(ctx, layout, request.Source, request.OwnerSID, request.Executable)
	if err != nil {
		return c, sessionowner.Descriptor{}, err
	}
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return c, sessionowner.Descriptor{}, err
	}
	generation, err := sourceGeneration(request.Source)
	if err != nil {
		return c, sessionowner.Descriptor{}, err
	}
	d := sessionowner.Descriptor{Schema: sessionowner.Schema, Generation: generation, Instance: instance, Source: request.Source, Executable: pin, RuntimeRoot: request.StateRoot, Endpoint: `\\.\pipe\PaperboatSessionOwner-` + instance + "-" + generation, UID: request.UID, GID: request.GID, OwnerSID: request.OwnerSID, Workspace: request.WorkspaceRoot, Shell: filepath.Join(system, "cmd.exe")}
	d, err = bindInitialSessionStore(ctx, c, d, request.SessionOwnerGeneration)
	if err != nil {
		return c, d, err
	}
	return c, d, d.Validate()
}
func PrepareSessionOwner(ctx context.Context, request Request) error {
	c, d, err := NativeSessionOwnerConfig(ctx, request)
	if err != nil {
		return err
	}
	return startPreparedSessionOwner(ctx, c, d)
}
func prepareSessionOwner(ctx context.Context, request Request, _ service.Layout) error {
	return PrepareSessionOwner(ctx, request)
}

func InstalledSessionOwnerCoordinator(ctx context.Context) (sessionowner.Coordinator, error) {
	cfg, err := LoadWindowsRuntimeConfig()
	if err != nil {
		return sessionowner.Coordinator{}, err
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		return sessionowner.Coordinator{}, err
	}
	request := Request{Platform: "windows", OwnerSID: cfg.OwnerSID, User: cfg.User, StateRoot: cfg.StateRoot, WorkspaceRoot: cfg.Workspace, Executable: layout.Binary, Source: cfg.Source, SessionOwnerGeneration: cfg.SessionOwnerGeneration}
	// A replacement that may still roll back owns both generations: the candidate's updater, already running on
	// the uncommitted record, must not retire the one the rollback restores (Windows test machine 2026-11-10: it did, and the
	// restored hostd had no session owner). Carrier reconciliation waits the same way (reconcileInstalledCarrier).
	lifecycle, err := newWindowsLifecycleManager(windowsRepairRequest(cfg), layout, true)
	if err != nil {
		return sessionowner.Coordinator{}, err
	}
	if err := lifecycle.RequireRecovered(ctx); err != nil {
		return sessionowner.Coordinator{}, hostInstallFailure("session owners wait for the pending installation to finish", err)
	}
	if err := cfg.Source.Verify(layout.Binary); err != nil {
		return sessionowner.Coordinator{}, err
	}
	recorded, err := SessionOwnerRecorded(ctx, request)
	if err != nil {
		return sessionowner.Coordinator{}, err
	}
	if !recorded {
		return sessionowner.Coordinator{}, sessionowner.ErrInvalid
	}
	c, d, err := NativeSessionOwnerConfig(ctx, request)
	// shortcut: no Installing probe on Windows, so Reconcile keeps every newer generation on other code; a crashed
	// install's candidate is withdrawn by its recovery instead (withdrawRecordedWindowsCandidate). Add a Windows
	// install-lock probe with Windows support (post-launch, PLAN 1.1).
	return sessionowner.Coordinator{Catalog: c, Active: d}, err
}
