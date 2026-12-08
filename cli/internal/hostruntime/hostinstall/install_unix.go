//go:build darwin || linux

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

func Install(ctx context.Context, request Request) error { return install(ctx, request, false) }
func install(ctx context.Context, request Request, nativeLockHeld bool) error {
	return installWithMaintenance(ctx, request, nativeLockHeld, nil)
}

func installWithMaintenance(ctx context.Context, request Request, nativeLockHeld bool, suppliedForce *bool) (resultErr error) {
	intent := unixEnrollmentInstall
	if suppliedForce != nil {
		intent = unixSuppliedInstall
	}
	return installWithIntent(ctx, request, nativeLockHeld, intent, suppliedForce, PreparedUpdateHooks{})
}

func installWithIntent(ctx context.Context, request Request, nativeLockHeld bool, intent unixInstallIntent, suppliedForce *bool, hooks PreparedUpdateHooks) (resultErr error) {
	if os.Geteuid() != 0 {
		return ErrNotPrivileged
	}
	owner := invokingUID()
	if intent == unixPreparedUpdate {
		owner = request.UID
	}
	if err := Validate(request, owner); err != nil {
		return err
	}
	// On macOS this directory holds the other installation state. `pb install` creates it; pairing a computer that
	// never ran it must too, or the steps below fail on its absence.
	if runtime.GOOS == "darwin" {
		if err := secureRootDirectory(installerStateDir(runtime.GOOS), 0o755); err != nil {
			return err
		}
	}
	paths := platformPaths()
	// Read once: the owner may `pb service start` mid-update, and every step must agree on the mode it installs.
	parked := hostdParked(paths)
	// retireParked removes the stopped previous hostd generation's unit once the update committed, so no reboot
	// brings it back (the reconcile sweep would leave a stopped one only until the next sweep).
	var retireParked func(context.Context) error
	hooks = hooks.bound(request)
	// hostd owns the runtime control plane; the root host service applies only the power policy.
	// The installing process is often another build (a signed update's helper is the previous
	// build; pb update --from runs the invoking CLI), so the candidate renders every unit it runs.
	legacyHost, hostd, updater, candidateUnits, err := candidateInstallers(ctx, request, paths, intent != unixEnrollmentInstall)
	if err != nil {
		return err
	}
	lifecycle, err := newLifecycleManager(request, paths, legacyHost, hostd, updater)
	if err != nil {
		return errors.Join(ErrInvalidRequest, err)
	}
	if !nativeLockHeld {
		activationLock, lockErr := lockUnixInstallState(ctx, paths.updateState)
		if lockErr != nil {
			return lockErr
		}
		if activationLock != nil {
			defer func() {
				resultErr = withCleanup("installation cleanup failed", resultErr, activationLock.Close())
			}()
		}
	}
	if intent != unixPreparedUpdate {
		if err := prepareUnixNativeRecovery(ctx, paths, request.UID, intent == unixSuppliedInstall); err != nil {
			return err
		}
	}
	// Only protected activation-lock infrastructure was created above. A corrupt or stale
	// service journal must stop the install before token, directory, binary, or
	// native declaration changes begin.
	if err := lifecycle.Recover(ctx); err != nil {
		return err
	}

	coldCarrier, err := preflightUnixCarrier(ctx, request, paths)
	var notServing *carrierNotServingError
	replaceCarrier := errors.As(err, &notServing)
	if replaceCarrier {
		err = nil
	}
	if err != nil {
		return err
	}
	var abortMaintenance func() error
	defer func() {
		if abortMaintenance != nil {
			cleanupErr := abortMaintenance()
			if intent == unixPreparedUpdate {
				resultErr = withCleanup("prepared update maintenance cleanup failed", resultErr, cleanupErr)
			}
		}
	}()
	// A pre-lifecycle binary transaction may still describe the fixed slot.
	// Recover its exact protected baseline before capturing the new native
	// transaction, after cold admission has proved legacy roles stopped.
	if intent != unixPreparedUpdate {
		if _, err := recoverInterrupted(paths); err != nil {
			return err
		}
	}

	if intent == unixSuppliedInstall && !coldCarrier {
		releaseCommittedStartupFence(ctx, hostd, paths)
	}

	// The guard is a separate system component: the update keeps the replaced one restorable and puts
	// it back if any later step fails, so a failed update leaves no component on the new version.
	var guardRestore guardUndo
	var carrierUpgrade *carrierUpgrade
	var candidateOwner candidateSessionOwner
	stageFailed := false // staging failed: the journal goes only after the candidate is withdrawn
	resultErr = lifecycle.Replace(ctx, func(ctx context.Context) error {
		if err := publishUnixControlLifetime(ctx, paths, hostd, coldCarrier); err != nil {
			return err
		}
		// Disable declarations that could reboot into an embedded native peer
		// before a separately owned carrier is admitted.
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
		// Every installation and update, signed updates included, brings the guard to this build's
		// version; the undo puts the prior guard back if the update does not commit.
		undo, err := installMachineGuardReversible(ctx, request, &machineguard.UnitSet{Files: candidateUnits.Guard, Revision: candidateUnits.GuardRevision})
		if err != nil {
			return err
		}
		guardRestore = undo
		if err := ensureHostdToken(paths, request); err != nil {
			return err
		}
		if err := ensureManagedDirectories(paths, request); err != nil {
			return err
		}
		if _, err := ensureEnvironmentHostCredential(ctx, paths, request); err != nil {
			return err
		}
		var journal installJournal
		if intent != unixPreparedUpdate {
			journal, err = newInstallJournal(paths, request.Source)
			if err != nil {
				return err
			}
			if len(journal.PreviousMetadata) == 0 {
				if journal.Pending, err = json.Marshal(request); err != nil {
					return err
				}
			}
			if err := writeJournal(paths.journal, journal); err != nil {
				return err
			}
			if err := updated.PrepareUnixNativeInstall(paths.updateState); err != nil {
				return errors.Join(err, removeJournal(paths.journal))
			}
		}
		if candidateOwner, err = newCandidateSessionOwner(request); err != nil {
			return err
		}
		// A signed update (unixPreparedUpdate) keeps no install journal, and the release gate refuses a version older
		// than the installed one (workerupdate Prepare), so it does not rewrite a retired owner's archive for an older
		// build; a failed one still restores the row from candidateOwner.previous in memory.
		if intent != unixPreparedUpdate && candidateOwner.previous != nil {
			journal.PreviousSessionOwner = candidateOwner.previous
			if err := writeJournal(paths.journal, journal); err != nil {
				return err
			}
		}
		carrierUpgrade, err = stageUnixUpgrade(ctx, request, paths, !coldCarrier && !replaceCarrier)
		if err != nil {
			return err
		}
		prepareCutover := func(ctx context.Context) error {
			if intent == unixPreparedUpdate {
				// The native lifecycle has captured and verified the prior source pin;
				// it owns restoration, so no competing binary rollback journal is made.
				request, err = activatePreparedCandidate(request, paths)
				if err != nil {
					return err
				}
			} else if err := activateBinary(paths.worker, paths.workerNext, paths.workerRollback); err != nil {
				return err
			}
			if intent != unixPreparedUpdate {
				journal.Stage, journal.UpdatedAt = "binaries_activated", time.Now().UTC()
				if err := writeJournal(paths.journal, journal); err != nil {
					return err
				}
			}
			if hooks.Stage != nil {
				if err := hooks.Stage(ctx); err != nil {
					return err
				}
			}

			// Admission pauses existing terminal acknowledgements too. Keep it open
			// through staging, then drain immediately before the native cutover.
			// A new hostd generation takes the listeners over while the serving
			// one finishes its accepted work, so nothing pauses for it.
			if hostdHandover(paths, request) && parked {
				// A parked hostd (`pb stop`) serves no listeners to hand over: stop its generation so the
				// candidate binds the lifecycle socket and parks in its place (tailscale updates a stopped node
				// and leaves it stopped, clientupdate/clientupdate.go).
				var err error
				if retireParked, err = stopInstalledHostd(ctx, request, paths); err != nil {
					return err
				}
			} else if suppliedForce != nil && !coldCarrier && !hostdHandover(paths, request) {
				timeout := 35 * time.Second
				if intent == unixPreparedUpdate {
					timeout = hooks.DrainTimeout + 5*time.Second
				}
				var err error
				abortMaintenance, err = prepareInstallMaintenance(ctx, hostd, paths, *suppliedForce, timeout)
				if err != nil {
					return err
				}
			}
			if intent == unixPreparedUpdate {
				if err := hooks.Prepare(ctx); err != nil {
					return err
				}
			}
			return nil
		}
		if err := stageAndStopUnixRuntimeRoles(ctx, request, paths, legacyHost, hostd, updater, prepareCutover); err != nil {
			if intent == unixPreparedUpdate {
				return err
			}
			// The candidate's session owner is withdrawn below, after lifecycle.Replace has moved hostd and the
			// worker back: withdrawing it here left them on the candidate without its descriptor (GO-4E). The journal
			// that carries its archive row goes only after that withdraw, so a kill or an incomplete rollback leaves
			// it for recovery.
			stageFailed = true
			return errors.Join(err, updated.RollbackUnixNativeInstall(paths.updateState))
		}
		if coldCarrier {
			if err := prepareColdUnixCarrier(ctx, request, paths, candidateUnits.Carrier); err != nil {
				return err
			}
		} else if replaceCarrier {
			if err := replaceUnservingUnixCarrier(ctx, request, paths, candidateUnits.Carrier); err != nil {
				return hostInstallFailure("the installed carrier was not serving and its replacement did not become ready; restoring the previous version", err)
			}
		}
		if err := carrierUpgrade.activate(); err != nil {
			return err
		}
		// A supplied install whose new roles do not come up is rolled back like one that fails validation below
		// (a Mac test VM, F14-03: killing the new daemon as it starts ended with a generic "installing failed" message).
		if runtime.GOOS == "darwin" {
			if _, err := retireLegacyMacJobs(ctx, service.ExecRunner{}, request.UID); err != nil {
				return hostInstallFailure("an older Paperboat service job could not be stopped; restoring the previous version", err)
			}
		}
		address := request.HelperListenAddress
		if parked {
			address = "" // a parked hostd serves no healthz
		}
		if err := activateUnixNativeRoles(ctx, nil, hostd, updater, address, runtime.GOOS != "linux"); err != nil {
			return notReadyIfSupplied(intent, err)
		}
		// The network moves last: until here the serving carrier kept every connection.
		if err := carrierUpgrade.switchNetwork(ctx); err != nil {
			return notReadyIfSupplied(intent, err)
		}

		validate := func(ctx context.Context) error {
			return unixInstallGate(ctx, request, paths, parked, hooks.Validate, func(ctx context.Context) error {
				return carrierUpgrade.confirmServing(ctx, carrierServingWait)
			})
		}
		return commitUnixCutover(ctx, intent, request, paths, parked, journal, validate)
	})
	resultErr = errors.Join(resultErr, carrierUpgrade.finish(ctx, resultErr != nil))
	if resultErr != nil && !errors.Is(resultErr, service.ErrLifecycleRollbackIncomplete) {
		// A failed attempt leaves no session owner of its own version; an incomplete rollback left hostd and the
		// worker on the candidate, which still need its descriptor (GO-4E).
		withdrawErr := candidateOwner.withdraw(context.WithoutCancel(ctx), paths.metadata, request.UID)
		if withdrawErr == nil && stageFailed {
			withdrawErr = removeJournal(paths.journal)
		}
		resultErr = errors.Join(resultErr, service.RollbackIncomplete(withdrawErr))
	}
	if resultErr != nil {
		return errors.Join(resultErr, finishMachineGuard(ctx, guardRestore, resultErr))
	}
	_ = finishMachineGuard(ctx, guardRestore, nil)
	if intent == unixSuppliedInstall {
		if err := finalizePreparedUpdateLocked(ctx, request.UID); err != nil {
			return err
		}
	}
	if retireParked != nil {
		// Committed: a removal that fails is left to the reconcile sweep, not reported as a failed update.
		if err := retireParked(ctx); err != nil {
			slog.Warn("previous hostd generation not removed; the reconcile sweep retries", "error", err)
		}
	}
	return nil
}

// hostdRunning reports whether the installed hostd unit runs.
var hostdRunning = func(ctx context.Context, hostd *service.Installer) (bool, error) {
	component, err := hostd.NativeComponent(nil)
	if err != nil {
		return false, err
	}
	status, err := component.Inspect(ctx)
	return status.Running, err
}

// prepareInstallMaintenance asks the serving hostd to admit maintenance. A stopped hostd has no work to protect and
// no socket to ask on: installing over it is the way to bring the machine back, so it proceeds (as repair and the
// Windows replacement do).
func prepareInstallMaintenance(ctx context.Context, hostd *service.Installer, paths installPaths, force bool, timeout time.Duration) (func() error, error) {
	if running, err := hostdRunning(ctx, hostd); err == nil && !running {
		return nil, nil
	}
	return prepareMaintenance(ctx, paths.hostdSocket, paths.hostdToken, force, timeout, "")
}

// releaseCommittedStartupFence lets the serving hostd drop the startup fence an earlier install left, before this
// install writes its own install journal, native-install state or lifecycle journal (each makes the updater report
// pending). Signed activations (unixPreparedUpdate) are not affected. hostd keeps that fence until the updater reports the earlier install committed, and
// probes once a second. An earlier install whose pb was killed finishes in its root step on its own; the next
// pb install takes the activation lock the moment that step ends and writes its own journals within that second,
// so the updater reports this install pending, the fence never drops, and the maintenance admission below
// refused it as busy (update matrix 12-05 S8, macOS: rerun after kill -9 failed, a retry ~30 s later passed).
// hostd runs the commit check itself and keeps the fence if the install did not commit; a failure here only
// leaves the admission below to refuse as before.
func releaseCommittedStartupFence(ctx context.Context, hostd *service.Installer, paths installPaths) {
	if running, err := hostdRunning(ctx, hostd); err != nil || !running {
		return
	}
	client, err := hostdTokenClient(paths.hostdSocket, paths.hostdToken, startupFenceCheckWait, "")
	if err != nil {
		return
	}
	checkCtx, cancel := context.WithTimeout(ctx, startupFenceCheckWait)
	defer cancel()
	_ = client.CompleteMaintenance(checkCtx)
}

// startupFenceCheckWait covers hostd's commit check (one updater status call, at most 3 s).
const startupFenceCheckWait = 5 * time.Second

// hostdHandover reports an update to another hostd generation: the candidate
// imports the serving generation's listeners instead of replacing a stopped one.
func hostdHandover(paths installPaths, request Request) bool {
	installed, err := loadInstallMetadata(paths.metadata, request.UID)
	return err == nil && installed.Source.SHA256 != request.Source.SHA256
}

// hostdParked reports the owner-stopped flag (`pb stop`) that makes every hostd generation park (worker_unix.go).
func hostdParked(paths installPaths) bool {
	return hostdproto.OwnerStoppedAt(filepath.Join(filepath.Dir(paths.hostdToken), "hostd", hostdproto.OwnerStoppedFile))
}

// stopInstalledHostd stops the installed source's hostd generation. It returns the removal of that generation's
// unit and definition, for after the update committed: a rollback until then starts it again.
func stopInstalledHostd(ctx context.Context, request Request, paths installPaths) (func(context.Context) error, error) {
	installed, err := loadInstallMetadata(paths.metadata, request.UID)
	if err != nil {
		return nil, err
	}
	generation, err := sourceGeneration(installed.Source)
	if err != nil {
		return nil, err
	}
	controller, err := service.HostdController(request.Platform, generation, request.UID, service.ExecRunner{})
	if err != nil {
		return nil, err
	}
	native, ok := controller.(service.NativeLifecycleController)
	if !ok {
		return nil, service.ErrLifecycleInvalid
	}
	definition := hostdGenerationDefinition(request.Platform, request.UID, generation)
	if err := native.Stop(ctx, definition); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		return sweepHostdGeneration(ctx, request, generation, definition, true)
	}, nil
}

// notReadyIfSupplied names a failed activation of a supplied install, which the caller rolls back.
func notReadyIfSupplied(intent unixInstallIntent, err error) error {
	if intent == unixSuppliedInstall && !diskFull(err) {
		return UpdateNotReady(err)
	}
	return err
}

// unixInstallGate is what an update must pass before it commits, on every Unix path (pb update, pb update --from,
// the scheduled updater, the installer re-run): the caller's own checks (the daemon), the new carrier serving, and
// the new hostd generation running and answered by its own version (confirmCandidateHostd).
func unixInstallGate(ctx context.Context, request Request, paths installPaths, parked bool, validate, confirmServing func(context.Context) error) error {
	if validate != nil {
		if err := validate(ctx); err != nil {
			return err
		}
	}
	if err := confirmServing(ctx); err != nil {
		return err
	}
	return confirmCandidateHostd(ctx, request, paths, parked)
}

// commitUnixCutover decides an activated cutover: it commits only through the gate (validate for an update, the new
// hostd for any other install); an error leaves the previous installation for the lifecycle to restore.
func commitUnixCutover(ctx context.Context, intent unixInstallIntent, request Request, paths installPaths, parked bool, journal installJournal, validate func(context.Context) error) error {
	if intent == unixPreparedUpdate {
		return commitValidatedPreparedUpdate(ctx, request, paths, validate)
	}
	journal.Stage, journal.UpdatedAt = "services_started", time.Now().UTC()
	if err := writeJournal(paths.journal, journal); err != nil {
		return err
	}
	if intent == unixSuppliedInstall {
		// Nothing is committed yet, so failing here restores the previous installation.
		if err := validate(ctx); err != nil {
			return UpdateNotReady(err)
		}
	} else if err := confirmCandidateHostd(ctx, request, paths, parked); err != nil {
		// Every other install (enrollment, installer re-run) commits only with its own hostd running too.
		return err
	}
	return commitPreparedInstallationLocked(ctx, request, paths, true)
}
