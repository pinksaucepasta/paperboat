//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

func Commit(ctx context.Context, request Request) error {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	if err := Validate(request, invokingUID()); err != nil {
		return err
	}
	return commitPreparedInstallation(ctx, request, platformPaths())
}

// commitPreparedInstallation is the separate commit step (commit-supplied): like every commit, it records the new
// version only while that version's own hostd runs and answers (confirmCandidateHostd).
func commitPreparedInstallation(ctx context.Context, request Request, paths installPaths) error {
	if err := confirmCandidateHostd(ctx, request, paths, hostdParked(paths)); err != nil {
		return err
	}
	return commitPreparedInstallationLocked(ctx, request, paths, false)
}

// checkPendingInstallation says why a pending installation cannot be committed as requested.
func checkPendingInstallation(journal installJournal, request Request) error {
	if journal.Stage != "services_started" {
		return hostInstallFailure("the pending installation has not started its services yet", ErrInvalidRequest)
	}
	if !sameCommittedArtifact(journal.Source, request.Source) {
		return hostInstallFailure("the pending installation is a different executable than the one being committed", ErrInvalidRequest)
	}
	return nil
}

func commitPreparedInstallationLocked(ctx context.Context, request Request, paths installPaths, nativeLockHeld bool) (resultErr error) {
	generation, err := sourceGeneration(request.Source)
	if err != nil {
		return err
	}
	journal, err := loadJournal(paths.journal)
	if installNotExistOnly(err) {
		installed, err := loadInstallMetadata(paths.metadata, request.UID)
		if err != nil {
			return err
		}
		if !sameCommittedArtifact(installed.Source, request.Source) || installed.SessionOwnerGeneration != generation {
			return hostInstallFailure("the recorded installation is not the executable being committed", ErrInvalidRequest)
		}
		return hostInstallFailure("the installed executable no longer matches its record", installed.Source.Verify(paths.worker))
	}
	if err != nil {
		return hostInstallFailure("inspecting installation state failed", ErrInvalidRequest, err)
	}
	if err := checkPendingInstallation(journal, request); err != nil {
		return err
	}
	request.Source = journal.Source // the same artifact; the journal's update policy is the one recorded
	if !nativeLockHeld {
		// Absent update state is no reason to commit unlocked: the lock creates the directory it needs.
		lock, lockErr := lockUnixInstallState(ctx, paths.updateState)
		if lockErr != nil {
			return lockErr
		}
		defer func() { resultErr = withCleanup("installation cleanup failed", resultErr, lock.Close()) }()
	}
	request.SessionOwnerGeneration = generation
	if err := writeInstallMetadata(paths.metadata, request); err != nil {
		return err
	}
	// TODO(l9-p5): the login user is recorded with statedir.WriteInstall (the operator marker is gone).
	if err := removeJournal(paths.journal); err != nil {
		return errors.Join(err, writeJournal(paths.journal, journal))
	}
	if err := updated.CommitUnixNativeInstall(paths.updateState); err != nil {
		return errors.Join(err, writeJournal(paths.journal, journal))
	}
	// Best effort: without it the inventory falls back to the slot's own time.
	_ = recordSlotActivation(paths, journal.Source.SHA256, time.Now())
	return removeInstallFile(paths.workerRollback)
}

// Repair re-applies both native role declarations as one transaction. The
// lifecycle journal is recovered before any declaration or service-manager
// mutation, so a stale/corrupt prior operation fails closed.
func Repair(ctx context.Context, request Request) error { return repairUnix(ctx, request, false) }

// repairUnix is Repair for a caller that may already hold the activation lock (see stopUnix).
func repairUnix(ctx context.Context, request Request, nativeLockHeld bool) (resultErr error) {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	if err := Validate(request, invokingUID()); err != nil {
		return err
	}
	paths := platformPaths()
	persisted, err := loadInstallMetadata(paths.metadata, request.UID)
	if err != nil {
		return err
	}
	if persisted.Source.SHA256 != request.Source.SHA256 || persisted.Source.Length != request.Source.Length || persisted.Source.Version != request.Source.Version {
		return ErrInvalidRequest
	}
	activationLock, err := lockInstallStateUnlessHeld(ctx, paths.updateState, nativeLockHeld)
	if err != nil {
		return err
	}
	defer func() { resultErr = withCleanup("repair cleanup failed", resultErr, activationLock.Close()) }()
	if err = prepareUnixNativeRecovery(ctx, paths, request.UID, false); err != nil {
		return err
	}
	persisted, err = loadInstallMetadata(paths.metadata, request.UID)
	if err != nil {
		return err
	}
	if persisted.Source != request.Source {
		return ErrInvalidRequest
	}
	request = persisted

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

	coldCarrier, err := preflightUnixCarrier(ctx, request, paths)
	if err != nil {
		return err
	}
	return lifecycle.Replace(ctx, func(ctx context.Context) error {
		if err := publishUnixControlLifetime(ctx, paths, hostd, coldCarrier); err != nil {
			return err
		}
		if coldCarrier {
			component, err := hostd.NativeComponent(nil)
			if err != nil {
				return err
			}
			if err := component.Stop(ctx); err != nil {
				return err
			}
			if err := component.Uninstall(ctx); err != nil {
				return err
			}
		}
		if err := ensureHostdToken(paths, request); err != nil {
			return err
		}
		if err := ensureManagedDirectories(paths, request); err != nil {
			return err
		}
		credentialCreated, err := ensureEnvironmentHostCredential(ctx, paths, request)
		if err != nil {
			return err
		}
		if _, err := checkRegularFile(paths.worker); err != nil {
			return hostInstallFailure("installed runtime binary could not be validated", ErrInvalidRequest, err)
		}
		if request.SessionOwnerGeneration != "" {
			if _, err := SessionOwnerRecorded(ctx, request); err != nil {
				return err
			}
		} else {
			component, err := hostd.NativeComponent(nil)
			if err != nil {
				return err
			}
			status, err := component.Inspect(ctx)
			if err != nil {
				return err
			}
			if status.Running {
				abort, err := PrepareSuppliedMaintenance(ctx, paths.hostdSocket, paths.hostdToken, false, "")
				if err != nil {
					return err
				}
				defer abort()
			}
			if err := stopUnixRuntimeRoles(ctx, legacyHost, hostd, updater); err != nil {
				return err
			}
		}
		if credentialCreated && request.SessionOwnerGeneration != "" {
			// A running systemd service cannot gain a newly declared credential
			// without a process restart. Repair is the explicit user-authorized
			// maintenance path for this one-time cutover.
			if err := stopUnixRuntimeRoles(ctx, legacyHost, hostd, updater); err != nil {
				return err
			}
		}
		request.Executable = paths.worker
		if err := PrepareSessionOwner(ctx, request); err != nil {
			return err
		}
		if coldCarrier {
			if err := prepareColdUnixCarrier(ctx, request, paths, nil); err != nil {
				return err
			}
		}
		if err := applyUnixNativeRoles(ctx, legacyHost, hostd, updater, request.HelperListenAddress); err != nil {
			return err
		}
		// A repair ends with its hostd running and answering as the installed version, like an update.
		if err := confirmCandidateHostd(ctx, request, paths, hostdParked(paths)); err != nil {
			return err
		}
		if request.SessionOwnerGeneration, err = sourceGeneration(request.Source); err != nil {
			return err
		}
		return writeInstallMetadata(paths.metadata, request)
	})
}

// RepairPersisted restores the exact previously installed host role without
// accepting caller-selected paths, commands, identities, or service names.
// It is the safe recovery path used by `pb tunnel create` when the durable
// host runtime is enrolled but stopped or damaged.
func RepairPersisted(ctx context.Context) error {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	uid := invokingUID()
	paths := platformPaths()
	request, err := loadInstallMetadata(paths.metadata, uid)
	if err != nil {
		return err
	}
	return Repair(ctx, request)
}
