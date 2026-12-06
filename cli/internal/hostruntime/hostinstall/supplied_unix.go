//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

// SuppliedBinary uses the same fixed paths, binary journal and enrolled service
// transaction as enrollment. An unbound installation starts only the user daemon;
// account-dependent roles are installed when enrollment supplies their identity.
// SuppliedBinary runs one step of installing a supplied executable. Validation proves the
// new version's non-privileged parts (the user's daemon) healthy after the roles were replaced and before
// anything is committed; a failure restores the previous installation.
func SuppliedBinary(ctx context.Context, input Request, operation string, hooks PreparedUpdateHooks) (resultErr error) {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	if input.Schema != SchemaV1 || input.Platform != runtime.GOOS || input.UID != invokingUID() || !validRunIdentity(input) {
		return ErrInvalidRequest
	}
	account, err := user.LookupId(strconv.Itoa(input.UID))
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if account.Username != input.User || account.HomeDir != input.Home || account.Gid != strconv.Itoa(input.GID) {
		return ErrInvalidRequest
	}
	group, err := user.LookupGroupId(account.Gid)
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if group.Name != input.Group {
		return ErrInvalidRequest
	}
	if input.UpdateBundle == "" {
		if input.SuppliedUpdate {
			input.Source.Distribution = installsource.Custom
			input.Source.AutomaticUpdates = false
		}
		if input.Source.Platform != runtime.GOOS || input.Source.Architecture != runtime.GOARCH {
			return ErrInvalidRequest
		}
		if err = verifyArtifact(input.Executable, input.UID, input.Platform); err != nil {
			return err
		}
		if err = input.Source.Verify(input.Executable); err != nil {
			return err
		}
	}
	paths := platformPaths(input.UID)
	if err := ensureSharedUserParents(paths); err != nil {
		return err
	}
	if err := secureRootDirectory(filepath.Dir(paths.metadata), 0755); err != nil {
		return err
	}
	if err = secureRootDirectory(paths.updateState, 0700); err != nil {
		return err
	}
	nativeLock, err := lockSuppliedNative(ctx, paths.updateState, operation, input.SuppliedUpdate)
	if err != nil {
		return err
	}
	defer func() {
		resultErr = withCleanup("native installation lock cleanup failed", resultErr, nativeLock.Close())
	}()
	// Signed activation already holds this lock before taking metadata custody.
	lock, err := LockSuppliedOperation(paths.metadata+".lock", 0)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("installation lock cleanup failed", resultErr, lock.Close()) }()
	fromBundle := operation == "install-supplied" && input.UpdateBundle != ""
	if fromBundle {
		resolved, cleanup, resolveErr := ResolveUpdateBundle(ctx, input, paths.updateState)
		if resolveErr != nil {
			return resolveErr
		}
		defer cleanup()
		input = resolved
	}
	// Recover the protected native owner before using an installation record
	// to bind the candidate. Recovery can restore a different prior source or
	// restart legacy roles; the later cold preflight must inspect that result.
	previous, err := loadInstallMetadata(paths.metadata, input.UID)
	if err != nil && !installNotExistOnly(err) {
		return err
	}
	if err == nil && !previous.EnrollmentPending {
		if e := prepareUnixNativeRecovery(ctx, paths, input.UID, operation == "install-supplied"); e != nil {
			return e
		}
	}
	if err == nil && !previous.EnrollmentPending {
		hostd, updater, e := pendingInstallers(previous, paths)
		if e != nil {
			return e
		}
		var host *service.Installer
		host, e = hostInstallerWithMissing(previous, paths, true)
		if e != nil {
			return e
		}
		lifecycle, e := newLifecycleManager(previous, paths, host, hostd, updater)
		if e != nil {
			return e
		}
		if e = lifecycle.Recover(ctx); e != nil {
			return e
		}
		previous, err = loadInstallMetadata(paths.metadata, input.UID)
		if err != nil && !installNotExistOnly(err) {
			return err
		}
	}
	if fromBundle && err == nil {
		if input.Source, err = ReplaceBundleSource(previous.Source, previous.EnrollmentPending, input.Source); err != nil {
			return err
		}
	}
	journal, journalErr := loadJournal(paths.journal)
	if journalErr != nil && !installNotExistOnly(journalErr) {
		return journalErr
	}
	if journalErr == nil && input.UpdateBundle != "" && operation != "install-supplied" {
		input.Source = journal.Source
		input.Executable = paths.worker
	}
	if journalErr == nil && journal.Source != input.Source {
		return hostInstallFailure("another Paperboat installation is pending; finish or recover it before replacing its source", ErrInvalidRequest)
	}
	bound := err == nil && !previous.EnrollmentPending
	request := unboundSuppliedRequest(input)
	if bound {
		request = boundSuppliedRequest(previous, input)
	} else {
		request.EnrollmentPending = true
	}
	switch operation {
	case "install-supplied":
		if bound {
			return installWithIntent(ctx, request, true, unixSuppliedInstall, &input.Force, hooks)
		}

		// The invoking CLI may be another build: the supplied executable renders its own guard units.
		rendered, err := renderCandidateWith(ctx, request.Executable, request)
		if err != nil {
			return err
		}
		if err = installMachineGuard(ctx, request, &machineguard.UnitSet{Files: rendered.Guard, Revision: rendered.GuardRevision}); err != nil {
			return err
		}
		if err = ensureUserLinger(ctx, request, paths); err != nil {
			return err
		}
		if err = ensureSharedUserParents(paths); err != nil {
			return err
		}
		if _, err = recoverInterrupted(paths); err != nil {
			return err
		}
		if err = secureRootDirectory(filepath.Dir(paths.worker), 0o755); err != nil {
			return err
		}
		if err = stageBinary(request.Executable, paths.workerNext, request.Source); err != nil {
			return err
		}
		journal, err := newInstallJournal(paths, request.Source)
		if err != nil {
			return err
		}
		if err = writeJournal(paths.journal, journal); err != nil {
			return err
		}
		if err = activateBinary(paths.worker, paths.workerNext, paths.workerRollback); err != nil {
			return errors.Join(err, rollbackFiles(paths, journal))
		}
		journal.Stage = "services_started"
		return writeJournal(paths.journal, journal)
	case "commit-supplied":
		request.Executable = paths.worker
		if err = request.Source.Verify(paths.worker); err != nil {
			return hostInstallFailure("the installed executable does not match the update being committed", err)
		}
		if bound {
			if err = Validate(request, invokingUID()); err != nil {
				return err
			}
			return commitPreparedInstallationLocked(ctx, request, paths, true)
		}
		return commitPreparedInstallationLocked(ctx, request, paths, true)
	case "rollback-supplied":
		return rollbackSupplied(ctx, paths, request, bound, input.UID)
	default:
		return ErrInvalidRequest
	}
}

// LockSuppliedOperation serializes a caller's complete transaction, or a root
// helper's mutation, without leaving a stale lock after the process exits.
func LockSuppliedOperation(path string, uid int) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || ownerUID(info) != uid || info.Mode().Perm() != 0600 {
		return nil, hostInstallFailure("invalid installation lock", ErrInvalidRequest, err, f.Close())
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			// Another installation (a killed update's root helper still finishing) holds the lock: the typed busy
			// refusal, so the caller says "retry" instead of a generic failure. Nothing was changed.
			// Returned unwrapped: the elevated helper maps only a direct *MaintenanceBusyTimeoutError to the busy exit
			// status the CLI turns into update_busy (hostruntimecmd serviceFailureExitCode); errors.Join would hide it.
			if closeErr := f.Close(); closeErr != nil {
				err = errors.Join(err, closeErr)
			}
			return nil, &MaintenanceBusyTimeoutError{Cause: err}
		}
		return nil, hostInstallFailure("Paperboat installation lock could not be acquired", err, f.Close())
	}
	return f, nil
}

// readRollbackJournal is the journal a rollback undoes. A bound install removes it when it commits, and a rollback
// that arrives later finds none: that is ErrNoPendingInstallation, never the raw lstat of the removed file.
func readRollbackJournal(paths installPaths) (installJournal, error) {
	journal, err := loadJournal(paths.journal)
	if installNotExistOnly(err) {
		return installJournal{}, hostInstallFailure("there is no pending installation to roll back; the new version stays installed", ErrNoPendingInstallation)
	}
	return journal, err
}

// suppliedActiveRequest binds lifecycle admission to the current fixed executable slot;
// persisted enrollment metadata can still describe the pre-transaction image.
func suppliedActiveRequest(previous Request, paths installPaths) (Request, error) {
	previous.Executable = paths.worker
	journal, journalErr := loadJournal(paths.journal)
	if journalErr != nil && !errors.Is(journalErr, os.ErrNotExist) {
		return Request{}, journalErr
	}
	if err := previous.Source.Verify(paths.worker); err == nil {
		return previous, nil
	}
	// Even a prepared journal may already own the fixed image: activation's
	// rename precedes persistence of the binaries_activated stage. Only either
	// protected transaction identity may authorize stopping the current slot.
	if journalErr == nil {
		if err := journal.Source.Verify(paths.worker); err == nil {
			previous.Source = journal.Source
			return previous, nil
		}
	}
	return Request{}, ErrInvalidRequest
}

// boundSuppliedRequest keeps the installed identity and points it at the supplied build. Every official build
// needs its own descriptor, also over a canary or dev install that never had one.
func boundSuppliedRequest(previous, input Request) Request {
	request := previous
	request.Executable, request.Source = input.Executable, input.Source
	if input.Source.Distribution == installsource.Official {
		if input.Artifact.Schema != "" {
			request.Artifact = input.Artifact
		} else {
			request.Artifact = RetargetInstallation(request.Artifact, input.Source)
		}
	}
	return request
}

// unboundSuppliedRequest is the installation a supplied binary starts when this
// machine is not enrolled yet. It keeps the control URL: a fresh machine guard
// reads the deployment's local access domain from that server.
func unboundSuppliedRequest(input Request) Request {
	return Request{Schema: input.Schema, Platform: input.Platform, User: input.User, UID: input.UID, GID: input.GID, Group: input.Group, Home: input.Home, Executable: input.Executable, Source: input.Source, ControlURL: input.ControlURL, EnrollmentPending: true}
}

// tryLockNative and lockNative take the activation lock at once or waiting; tests replace them.
var (
	tryLockNative       = updated.TryLockUnixNativeInstall
	lockNative          = updated.LockUnixNativeInstall
	activationCandidate = updated.UnixActivationCandidate
)

// lockSuppliedNative takes the activation lock for one supplied-install step. Starting an explicit update
// refuses at once while a signed activation holds it: waiting sat silent for its whole stability window (smoke 11-26,
// removed machine .8 to .9), and the caller says which update is finishing. Its commit and rollback steps belong
// to the update already under way and wait: the updater install-supplied just restarted takes the lock briefly
// as it starts, and refusing there reported "busy ... installed version is unchanged" after the services had
// been replaced (smoke 11-27 linuxpool-3, 5 of 10 same-version pb update --from).
//
// A commit or rollback that finds the lock held says once what it waits for, and waits at most one signed
// activation attempt, or the caller's shorter deadline: a signed activation queued in the gap after a bound
// install-supplied committed would otherwise hold pb update --from silent.
func lockSuppliedNative(ctx context.Context, root, operation string, explicit bool) (io.Closer, error) {
	if !explicit {
		return lockNative(ctx, root)
	}
	lock, err := tryLockNative(root)
	if !errors.Is(err, updated.ErrActivationPending) {
		return lock, err
	}
	candidate := activationCandidate(root)
	if operation == "install-supplied" && candidate != "" {
		return nil, hostdproto.ErrMaintenanceBusy
	}
	update := "another Paperboat update"
	if candidate != "" {
		update = "the Paperboat update to " + candidate
	}
	if operation == "install-supplied" {
		return waitSuppliedInstall(ctx, root)
	}
	wait := suppliedCommitWait
	if operation == "rollback-supplied" {
		// The root step gets no deadline from its caller, which stops waiting for it after 45 s
		// (hostruntimecmd rollback); an orphaned rollback must not run minutes later over a newer activation.
		wait = suppliedRollbackWait
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		wait = time.Until(deadline)
	}
	if wait <= 0 {
		return nil, fmt.Errorf("waiting for the update operation before installing: %w", errors.Join(updated.ErrActivationPending, context.DeadlineExceeded))
	}
	fmt.Fprintf(suppliedWaitOutput, "Waiting for %s that is finishing on this computer (at most %d min)\n", update, int((wait+time.Minute-1)/time.Minute))
	bounded, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	return lockNative(bounded, root)
}

// suppliedCommitWait bounds a commit or rollback waiting for a signed activation: one whole helper attempt
// (resolve, drain, canary, stability window, rollback, readiness) fits the update control bound, not the
// 10 min window alone.
const suppliedCommitWait = 15 * time.Minute

// suppliedInstallWait bounds an explicit update waiting for another install's root step (a few minutes on a busy
// disk, then its readiness waits), well inside the invoking pb's 15 min bound for the step.
const suppliedInstallWait = 10 * time.Minute

// waitSuppliedInstall: with no signed activation the lock holder is another install's root step, typically one
// whose pb was killed and that is still finishing (update matrix 12-05 S8: an immediate rerun refused with
// update_busy although that step ended on its own). It waits for it, but refuses as busy as soon as a signed
// activation hands off (it holds the lock for its whole stability window, smoke 11-26) or the bound passes.
func waitSuppliedInstall(ctx context.Context, root string) (io.Closer, error) {
	wait := suppliedInstallWait
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < wait {
		wait = time.Until(deadline)
	}
	fmt.Fprintf(suppliedWaitOutput, "Waiting for another Paperboat install that is finishing on this computer (at most %d min)\n",
		int((wait+time.Minute-1)/time.Minute))
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	ticker := time.NewTicker(suppliedInstallPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			// wait is clamped to the caller's deadline, so both timers fire
			// together; a deadline running out is the same busy refusal as
			// timeout.C, whichever case select picks. Cancel still propagates.
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return nil, hostdproto.ErrMaintenanceBusy
			}
			return nil, ctx.Err()
		case <-timeout.C:
			return nil, hostdproto.ErrMaintenanceBusy
		case <-ticker.C:
		}
		lock, err := tryLockNative(root)
		if !errors.Is(err, updated.ErrActivationPending) {
			return lock, err
		}
		if activationCandidate(root) != "" {
			return nil, hostdproto.ErrMaintenanceBusy
		}
	}
}

var suppliedInstallPoll = 500 * time.Millisecond

// suppliedRollbackWait keeps the lock wait a small part of the 45 s the invoking pb gives rollback-supplied;
// the restore after it is not bounded here (the root step gets no deadline from its caller).
const suppliedRollbackWait = 10 * time.Second

// suppliedWaitOutput is the root step's stderr, which the invoking pb prints; tests replace it.
var suppliedWaitOutput io.Writer = os.Stderr

// rollbackStop and rollbackRestore are the nested steps of a bound rollback; tests replace them to see the lock flag.
var (
	rollbackStop    = stopUnix
	rollbackRestore = restoreAfterRollback
)

// rollbackSupplied undoes a pending supplied installation. Its caller (SuppliedBinary) holds the activation lock for
// the whole run, so the nested stop and restore must not take it again: flock refuses a second descriptor even in
// one process, and they waited out the CLI's recovery context instead of restoring.
func rollbackSupplied(ctx context.Context, paths installPaths, request Request, bound bool, uid int) error {
	journal, err := readRollbackJournal(paths)
	if err != nil {
		return err
	}
	if bound {
		// The current image may already be serving. Restoring its pathname
		// alone does not replace the running supervisor or its worker.
		if err = rollbackStop(ctx, request, true); err != nil {
			return err
		}
	}
	if err = rollbackFiles(paths, journal); err != nil {
		return hostInstallFailure("Paperboat installation rollback is incomplete and runtime services may be stopped; retry pb install using the same installer executable to recover the retained installation journal", err)
	}
	if !bound {
		return nil
	}
	return rollbackRestore(ctx, paths, uid, true)
}

// restoreAfterRollback restarts the installation the rollback put back.
func restoreAfterRollback(ctx context.Context, paths installPaths, uid int, nativeLockHeld bool) error {
	restored, err := loadInstallMetadata(paths.metadata, uid)
	if err != nil {
		return err
	}
	restored.Executable = paths.worker
	return restorePriorNativeRuntime(ctx, restored, nativeLockHeld)
}
