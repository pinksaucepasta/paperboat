//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

func Uninstall(ctx context.Context, request Request) error {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	if err := Validate(request, invokingUID()); err != nil {
		return err
	}
	return uninstallValidated(ctx, request, platformPaths(request.UID))
}

func UninstallPersisted(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	uid := invokingUID()
	paths := platformPaths(uid)
	request, err := loadInstallMetadata(paths.metadata, uid)
	if err != nil {
		return err
	}
	return uninstallValidated(ctx, request, paths)
}

// ResetCLIForCurrentAccount proves the fixed account CLI before destructive reset.
func ResetCLIForCurrentAccount() (string, error) {
	if os.Geteuid() != 0 {
		return "", ErrNotPrivileged
	}
	paths := platformPaths(invokingUID())
	if _, err := os.Lstat(paths.worker); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	for path := paths.worker; path != string(filepath.Separator); path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if info.Mode()&os.ModeSymlink != 0 || ownerUID(info) != 0 || info.Mode().Perm()&0022 != 0 {
			return "", ErrInvalidRequest
		}
		if path == paths.worker && !info.Mode().IsRegular() {
			return "", ErrInvalidRequest
		}
	}
	request, err := loadInstallMetadata(paths.metadata, invokingUID())
	if err == nil && request.Source.Verify(paths.worker) == nil {
		return paths.worker, nil
	}
	// No usable record: an earlier reset removed it, or a half-install (failed
	// pair or update) left one that is unreadable or names another build. The
	// protected slot's own Paperboat identity decides, as when it is absent.
	if _, err := installsource.Inspect(paths.worker, "reset", installsource.Custom); err != nil {
		return "", err
	}
	return paths.worker, nil
}

type resetCLIContextKey struct{}

// UninstallPersistedPreservingCLI keeps only keep, the CLI that
// ResetCLIForCurrentAccount proved.
func UninstallPersistedPreservingCLI(ctx context.Context, keep string) error {
	return UninstallPersisted(context.WithValue(ctx, resetCLIContextKey{}, keep))
}

// Stop stops hostd and updated in dependency order without removing their
// declarations. Recovery is always performed first so an interrupted prior
// install/repair cannot be hidden by a new stop request.
func Stop(ctx context.Context, request Request) error { return stopUnix(ctx, request, false) }

// stopUnix is Stop for a caller that may already hold the activation lock (rollback-supplied): flock on a second
// descriptor of the same file conflicts even in one process, so re-locking would wait out the caller's context.
func stopUnix(ctx context.Context, request Request, nativeLockHeld bool) (resultErr error) {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	if err := Validate(request, invokingUID()); err != nil {
		return err
	}
	paths := platformPaths(request.UID)
	activationLock, err := lockInstallStateUnlessHeld(ctx, paths.updateState, nativeLockHeld)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("stop cleanup failed", resultErr, activationLock.Close()) }()
	if err = prepareUnixNativeRecovery(ctx, paths, request.UID, false); err != nil {
		return err
	}

	hostd, updater, err := pendingInstallers(request, paths)
	if err != nil {
		return errors.Join(ErrInvalidRequest, err)
	}
	var legacyHost *service.Installer
	legacyHost, err = hostInstallerWithMissing(request, paths, true)
	if err != nil {
		return errors.Join(ErrInvalidRequest, err)
	}
	lifecycle, err := newLifecycleManager(request, paths, legacyHost, hostd, updater)
	if err != nil {
		return errors.Join(ErrInvalidRequest, err)
	}
	if err := lifecycle.Recover(ctx); err != nil {
		return err
	}
	return lifecycle.Replace(ctx, func(ctx context.Context) error { return stopUnixRuntimeRoles(ctx, legacyHost, hostd, updater) })
}

func uninstallValidated(ctx context.Context, request Request, paths installPaths) (resultErr error) {
	if request.EnrollmentPending {
		// Before pairing there are only supplied bytes and installation state;
		// enrolled role definitions require an identity and health endpoint that
		// do not exist yet. The caller's inventory sweep handles any stale roles.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := restoreUserLinger(ctx, request, paths); err != nil {
			return withUninstallStage("uninstall_linger", err)
		}
		return withUninstallStage("uninstall_files", errors.Join(removeCommandLinkUnlessKept(ctx, request, paths), removeInstalledFiles(ctx, paths)))
	}
	hostd, updater, err := pendingInstallers(request, paths)
	if err != nil {
		return withUninstallStage("uninstall_prepare", errors.Join(ErrInvalidRequest, err))
	}
	var legacyHost *service.Installer
	legacyHost, err = hostInstallerWithMissing(request, paths, true)
	if err != nil {
		return withUninstallStage("uninstall_prepare", errors.Join(ErrInvalidRequest, err))
	}
	lifecycle, err := newLifecycleManager(request, paths, legacyHost, hostd, updater)
	if err != nil {
		return withUninstallStage("uninstall_prepare", errors.Join(ErrInvalidRequest, err))
	}
	controller := service.UnixUpdateActivator{Platform: request.Platform, UID: request.UID, Runner: service.ExecRunner{}}
	activationLock, err := updated.LockUnixActivationForUninstall(ctx, paths.updateState, controller.RemoveForUninstall)
	if err != nil {
		return withUninstallStage("uninstall_lock", err)
	}
	if activationLock != nil {
		defer func() {
			resultErr = withCleanup("installation cleanup failed", resultErr, withUninstallStage("uninstall_lock_close", activationLock.Close()))
		}()
	}

	if activationLock != nil {
		if err := updated.RetireUnixActivationForUninstall(ctx, paths.updateState, controller); err != nil {
			return withUninstallStage("uninstall_recover", err)
		}
	}
	if err := prepareUnixNativeRecovery(ctx, paths, request.UID, false); err != nil {
		return withUninstallStage("uninstall_recover", err)
	}
	// Recovery is intentionally before the first stop/remove operation. A
	// malformed or stale journal therefore leaves native declarations intact
	// for an explicit repair decision.
	if err := lifecycle.Recover(ctx); err != nil {
		return withUninstallStage("uninstall_recover", err)
	}
	restorePower := func(restoreCtx context.Context) error {
		return hostservice.NewPlatformApplier(filepath.Join(paths.runtimeState, "power-baseline.json")).Apply(restoreCtx, hostservice.AllowSleep)
	}
	return finalizeUninstall(ctx, request, paths, func(ctx context.Context) error {
		if err := RetireSessionOwners(ctx, request, true); err != nil {
			return withUninstallStage("uninstall_sessions", err)
		}
		if err := uninstallWithActivation(ctx, controller.RemoveForUninstall, lifecycle.Uninstall); err != nil {
			return err
		}
		// Generations still retiring after an update are not lifecycle components.
		return withUninstallStage("uninstall_generations", sweepGenerations(ctx, request, "", true))
	}, restorePower)
}

// finalizeUninstall is the only path allowed to remove installed binaries and
// metadata. Native removal and host power restoration must both succeed first;
// otherwise an active or partially restored service could be left pointing at
// files that have already been deleted.
func finalizeUninstall(ctx context.Context, request Request, paths installPaths, uninstallService func(context.Context) error, restorePower func(context.Context) error) error {
	if ctx == nil || uninstallService == nil || restorePower == nil {
		return ErrInvalidRequest
	}
	if err := uninstallService(ctx); err != nil {
		return withUninstallStage("uninstall_services", err)
	}
	if err := restorePower(ctx); err != nil {
		return withUninstallStage("uninstall_power", err)
	}
	if err := restoreUserLinger(ctx, request, paths); err != nil {
		return withUninstallStage("uninstall_linger", err)
	}
	// A reset retains its CLI slot (ResetCLIForCurrentAccount), so the account keeps the link to it: `pb pair` follows.
	linkErr := removeCommandLinkUnlessKept(ctx, request, paths)
	journal, journalErr := loadJournal(paths.journal)
	if journalErr == nil {
		return withUninstallStage("uninstall_files", errors.Join(linkErr, rollbackFiles(paths, journal)))
	}
	if !installNotExistOnly(journalErr) {
		return withUninstallStage("uninstall_journal", errors.Join(linkErr, journalErr))
	}
	return withUninstallStage("uninstall_files", errors.Join(linkErr, removeInstalledFiles(ctx, paths)))
}

// removeCommandLinkUnlessKept leaves the link when a reset retains this installation's CLI slot
// (ResetCLIForCurrentAccount): the account keeps the link to it, so `pb pair` follows.
func removeCommandLinkUnlessKept(ctx context.Context, request Request, paths installPaths) error {
	if keep, _ := ctx.Value(resetCLIContextKey{}).(string); keep == paths.worker {
		return nil
	}
	return removeCommandLink(request, paths)
}

// removeCommandLink removes the ~/.local/bin/pb link the install made, so the account is not left with a `pb` that
// points at the system copy this uninstall removes ("command not found"). The user-level cleanup also removes it, but
// only after the service stopped; the link is this installation's, whatever that cleanup decides. A link to anything
// else, or a regular file, is the account's own and stays.
func removeCommandLink(request Request, paths installPaths) error {
	if !filepath.IsAbs(request.Home) || paths.worker == "" {
		return nil
	}
	bin := filepath.Join(request.Home, ".local", "bin")
	link := filepath.Join(bin, "pb")
	if target, err := os.Readlink(link); err == nil && target == paths.worker {
		if err := os.Remove(link); err != nil && !installNotExistOnly(err) {
			return err
		}
	}
	return removeCommandBackups(bin, request.UID, paths.worker)
}

// removeCommandBackups removes the .pb-backup-<n> links an interrupted command replacement left beside ~/.local/bin/pb
// (installWorkerCommand): only a symlink of that exact name, owned by the account, pointing at this installation's
// worker. A regular file there is the account's own previous pb and stays; a symlink is removed, never followed.
func removeCommandBackups(bin string, uid int, worker string) error {
	for _, directory := range []string{filepath.Dir(bin), bin} {
		if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
			return nil // absent, or a link the account made (~/.local or its bin): not ours to walk
		}
	}
	entries, err := os.ReadDir(bin)
	if err != nil {
		return nil
	}
	var failures []error
	for _, entry := range entries {
		digits, ok := strings.CutPrefix(entry.Name(), ".pb-backup-")
		if !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
			continue
		}
		path := filepath.Join(bin, entry.Name())
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); !ok || int(stat.Uid) != uid {
			continue
		}
		if target, err := os.Readlink(path); err != nil || target != worker {
			continue
		}
		if err := os.Remove(path); err != nil && !installNotExistOnly(err) {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func uninstallWithActivation(ctx context.Context, retire, uninstall func(context.Context) error) error {
	if err := retire(ctx); err != nil {
		return withUninstallStage("uninstall_activator", err)
	}
	return withUninstallStage("uninstall_services", uninstall(ctx))
}
