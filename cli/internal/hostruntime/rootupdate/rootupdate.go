// Package rootupdate is paperboatd's updater (ARCH-SIMPLIFY 1.7, contract part P7). It runs inside the one root /
// SYSTEM service:
//
//   - discover and download the release with the signed-metadata (TUF) code (tuf.go), verify length, digest,
//     executable format and the native signature in root/update before anything installed is touched;
//   - the download is staged beside the installed binary (same filesystem), verified, and run once for its
//     version; then the running binary is kept as statedir.UpdateDir()/pb.previous, update/pending.json is
//     written, the staged file is swapped in (Unix: one rename; Windows: the running pb.exe is moved aside to a
//     per-version name, the new one moved in), and paperboatd restarts through Deps.Restart (Unix: exec in place,
//     so a container's PID 1 survives; Windows: exit for SCM recovery);
//   - EarlyStart, first thing in `pb daemon`, counts starts of a pending update: a second start restores
//     pb.previous before anything else (a binary that dies early is not restarted forever);
//   - ConfirmOrRollback waits for the host child's ready line and for it to stay ready for the stability window; if
//     either fails, it restores pb.previous, marks the version bad (never installed again automatically) and restarts.
//     Every update (automatic, `pb update`, a supplied build) confirms through this one function.
//
// Which version is installed: the one this computer's server names (server_version.go), and only when our signed list has it.
// No caller can supply a URL: the release source is the binary's own build (buildinfo.ReleaseRepository) and the installed
// binary is the running executable. The caller-supplied inputs are the administrator's: Join's version and ApplySupplied's file path (`pb update --from`, root or administrator only): the file is copied from one opened
// handle, and every later check and the install use that copy. The sessions child is never stopped by an update, and
// the old host child keeps serving accepted work until it drains, so terminals, SSH, exec and open tunnel streams into
// this computer survive. The local daemon and private access are not handed over: they stop and start again.
package rootupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsbuild"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/binarytarget"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesignature"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/shared/clientupdate"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

const (
	defaultBusyLimit  = 30 * time.Minute
	defaultBusyPoll   = 30 * time.Second
	defaultReadyLimit = 90 * time.Second
	defaultReadyPoll  = 2 * time.Second
	// defaultStabilityWindow: after the host child says ready it must stay ready this long before the update is
	// confirmed, so a candidate that fails seconds after ready rolls back too (the automatic path and a supplied
	// build go through the same ConfirmOrRollback).
	defaultStabilityWindow = time.Minute
	defaultStabilityPoll   = 250 * time.Millisecond
	installWait            = 5 * time.Second // how long ConfirmOrRollback waits for Run to install the updater
	manualTimeout          = 15 * time.Minute
	// checkInterval: a check asks this computer's own server one cached answer, and the release server only when that names
	// a newer version. It bounds how late a raised minimum is noticed.
	checkInterval    = time.Hour
	restartDelay     = time.Second // lets the admin answer to OpUpdateNow reach the CLI before the restart
	readyCallTimeout = 10 * time.Second
	// rollbackStarts: the start of a pending update at which EarlyStart restores the previous binary (the first
	// start is the new binary's own; a second one means it stopped before ConfirmOrRollback finished).
	rollbackStarts = 2
)

var (
	ErrUnsupported = errors.New("this container's pb belongs to its image, and Paperboat runs here without root, so it cannot replace it: build the image with the new version and start the container again")
	ErrNoSource    = errors.New("unavailable: this build has no official release source")
	ErrInProgress  = errors.New("an update is already in progress")
	// ErrSettingsBusy: a settings save waited settingsWait for an automatic install's swap to finish.
	ErrSettingsBusy = errors.New("an update is being installed right now; run pb update settings again in a minute")
	// errWindowClosed: automatic updates were switched off or retimed before the swap; nothing was installed.
	errWindowClosed = errors.New("automatic updates were switched off or retimed")
	ErrNotRunning   = errors.New("the updater is not running")
	ErrRolledBack   = errors.New("the update failed its health check and the previous version was restored")
	ErrNoRestart    = errors.New("unavailable: the service cannot restart itself")
	// ErrRestoreFailed: a rollback could not put the previous version back. pending.json is kept and every later
	// start retries the restore, so the caller must keep serving (log it), never exit on it.
	ErrRestoreFailed = errors.New("the previous version could not be restored")
)

// Source finds one version in our signed list and fetches it (TUFSource in production).
type Source interface {
	Resolve(ctx context.Context, version string) (Release, bool, error)
	ResolveManual(ctx context.Context, version string) (Release, bool, error)
	Fetch(context.Context, Release) (io.ReadCloser, error)
}

// Deps is what paperboatd (P2 Unix, P6 Windows) gives the updater. Zero values take the production defaults.
type Deps struct {
	// Version is the running version (default buildinfo.Version).
	Version string
	// Binary is the installed executable this process runs (default os.Executable with links resolved). paperboatd
	// is started by its unit from the fixed install path, so this is /usr/lib/paperboat/pb (Linux),
	// /Library/Application Support/Paperboat/bin/pb (macOS) or the installed pb.exe.
	Binary string
	// MachineID is the machine's ID from the host child's identity; "" when signed out. Used for rollout cohorts.
	MachineID func(context.Context) (string, error)
	// Server is the server this computer is registered with (root/install.json), and AskServer reads its public update policy:
	// the version it names and the oldest it accepts.
	Server    func() string
	AskServer func(ctx context.Context, server string) (clientupdate.Policy, error)
	// Eligible reports a running, signed-in machine whose service the owner did not disable (host child running and
	// signed in, paperboatd enabled at boot). The automatic updater acts only then (user decision 2026-12-07); nil
	// means never. `pb update` (Now) works regardless.
	Eligible func(context.Context) bool
	// Busy reports an open SSH stream or file transfer (default HostBusy(LoginUserSID): GET /v1/local/busy).
	Busy BusyFunc
	// LoginUserSID is the login user's SID on Windows (the account allowed to serve the work pipe).
	LoginUserSID string
	// AutomaticDefault is the automatic-update setting when root/update/settings.json does not exist.
	AutomaticDefault bool
	Log              *slog.Logger

	// Restart replaces the running paperboatd after an update or rollback (supervisor.Platform.Restart: Unix exec
	// in place, Windows exit for SCM recovery). Required for updating; the updater never exits by itself.
	Restart func(context.Context) error
	// BeforeRestart runs right before every Restart (P2 wires the machine guard's fail-closed, Fable D1).
	BeforeRestart func()
	// RestartBlocked says why Restart could not bring the new binary up (hostinstall.UpdateRestartBlocked: a disabled
	// Windows service); an install is refused before anything changes. nil: Restart always can.
	RestartBlocked func(context.Context) error

	// Belongs reports whether this computer is registered with a server, signed in or not. An error (the host child does not
	// answer) is not a no: Join refuses then.
	Belongs func(context.Context) (bool, error)

	// Test seams.
	NewSource func(machineID string) (Source, error)
	// Validate checks the staged file's executable format for platform and architecture (default binarytarget.Validate).
	Validate func(path, platform, architecture string) error
	// Verify checks the staged file's native OS code signature (default nativesignature); the format is Validate's.
	Verify func(ctx context.Context, path string, release Release) error
	// VersionOf runs the staged binary and returns the version it reports (default: `<staged> --version --json`).
	VersionOf func(ctx context.Context, path string) (string, error)
	// CheckBinary refuses an installed binary that is not root-owned in a root-owned directory (Unix).
	CheckBinary func(path string) error
	Now         func() time.Time
	BusyLimit   time.Duration
	BusyPoll    time.Duration
	ReadyLimit  time.Duration
	ReadyPoll   time.Duration
	// StabilityWindow and StabilityPoll: how long, and how often checked, the host child must stay ready after its
	// ready line before ConfirmOrRollback confirms the update.
	StabilityWindow time.Duration
	StabilityPoll   time.Duration
	// Gate is the worker's update gate (default HostGate(LoginUserSID)): file transfers are drained before a swap.
	Gate GateFunc
	// Probe is the ready host child's own report (GET /v1/snapshot on the work socket): taken before the swap as the
	// baseline and compared after the stability window (notWorse). nil skips the comparison.
	Probe func(context.Context) (Health, error)
	// SettleLimit bounds how long the comparison waits for a report no worse than the baseline.
	SettleLimit time.Duration
	// Paused reports that the host child is down on purpose (an admin stop, hold or reset; P2 wires its hold marker).
	// While it is, the stability window stands still instead of counting a not-ready host child as a failure.
	Paused func() bool
	// HostFailure says how the host child last ended by itself, "" when it did not; a rollback's reason names it.
	HostFailure func() string
	// Supported overrides the root / release-source check (tests).
	Supported func() error
}

// Updater is one paperboatd's updater. The package functions use the one Run installed.
type Updater struct {
	deps      Deps
	mu        sync.Mutex
	available atomic.Value // string: the signed version the server names, when it is newer than the running one
	// unavailable is why the version the server names cannot be installed (unavailable*), held what an automatic update waits for.
	unavailable, held atomic.Value
	scheduler         atomic.Pointer[autoupdate.Scheduler]
	// stuckReader: a supplied-file reader the update gave up on is still blocked in its file system (snapshotSupplied).
	stuckReader atomic.Bool
}

var current atomic.Pointer[Updater]

// New builds an updater with defaults filled in.
func New(deps Deps) *Updater {
	if deps.Version == "" {
		deps.Version = buildinfo.Version
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	if deps.Busy == nil {
		deps.Busy = HostBusy(deps.LoginUserSID)
	}
	if deps.Gate == nil {
		deps.Gate = HostGate(deps.LoginUserSID)
	}
	if deps.NewSource == nil {
		deps.NewSource = newTUFSource
	}
	if deps.Validate == nil {
		deps.Validate = binarytarget.Validate
	}
	if deps.Verify == nil {
		deps.Verify = verifyNative
	}
	if deps.VersionOf == nil {
		deps.VersionOf = readStagedVersion
	}
	if deps.CheckBinary == nil {
		deps.CheckBinary = checkBinaryLocation
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.BusyLimit <= 0 {
		deps.BusyLimit = defaultBusyLimit
	}
	if deps.BusyPoll <= 0 {
		deps.BusyPoll = defaultBusyPoll
	}
	if deps.ReadyLimit <= 0 {
		deps.ReadyLimit = defaultReadyLimit
	}
	if deps.ReadyPoll <= 0 {
		deps.ReadyPoll = defaultReadyPoll
	}
	if deps.StabilityWindow <= 0 {
		deps.StabilityWindow = defaultStabilityWindow
	}
	if deps.StabilityPoll <= 0 {
		deps.StabilityPoll = defaultStabilityPoll
	}
	if deps.SettleLimit <= 0 {
		deps.SettleLimit = defaultSettleLimit
	}
	if deps.Supported == nil {
		deps.Supported = supported
	}
	return &Updater{deps: deps}
}

func currentOrDefault() *Updater {
	if updater := current.Load(); updater != nil {
		return updater
	}
	return New(Deps{})
}

// Run installs the updater for Now/State and runs the periodic automatic check until ctx ends. It returns at once
// (nil) where updates are not supported (user mode, a build with no release source).
func Run(ctx context.Context, deps Deps) error {
	updater := New(deps)
	updater.removeStaleCopies()
	current.Store(updater)
	return updater.Run(ctx)
}

// Now is OpUpdateNow: go up to the version the server names. On success paperboatd restarts (Deps.Restart)
// shortly after the answer is returned.
func Now(ctx context.Context) (json.RawMessage, error) { return running(ctx, (*Updater).Now) }

// ToServer is OpToServerVersion and Join OpJoinVersion (see the methods).
func ToServer(ctx context.Context, agreed string) (json.RawMessage, error) {
	return running(ctx, func(u *Updater, ctx context.Context) (json.RawMessage, error) { return u.ToServer(ctx, agreed) })
}

func Join(ctx context.Context, version string) (json.RawMessage, error) {
	return running(ctx, func(u *Updater, ctx context.Context) (json.RawMessage, error) { return u.Join(ctx, version) })
}

func running(ctx context.Context, run func(*Updater, context.Context) (json.RawMessage, error)) (json.RawMessage, error) {
	updater := current.Load()
	if updater == nil {
		return nil, ErrNotRunning
	}
	return run(updater, ctx)
}

// State is OpUpdateState.
func State() (json.RawMessage, error) { return currentOrDefault().State() }

// ConfirmOrRollback is called once at paperboatd start, after the admin socket serves and the host child was
// started. ready reports the host child's "ready" line on the supervisor pipe (work socket listening). Call it after
// Run has installed the updater (or pass the same Deps to New) so it can restart.
func ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error {
	return waitCurrent(ctx).ConfirmOrRollback(ctx, ready)
}

// waitCurrent is the updater Run installs: paperboatd starts Run and the confirmation side by side, and the confirmation
// must use Run's updater (its Restart, and the one lock apply shares with it), not a default made a moment too early.
func waitCurrent(ctx context.Context) *Updater {
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(installWait)
	defer timeout.Stop()
	for current.Load() == nil {
		select {
		case <-ctx.Done():
			return currentOrDefault()
		case <-timeout.C:
			return currentOrDefault()
		case <-ticker.C:
		}
	}
	return currentOrDefault()
}

// EarlyStart is called first thing in `pb daemon` (before the install record, sockets or children). It counts the
// starts of a pending update; at the second start of the same pending version it restores pb.previous, marks the
// version bad and calls restart. Caller contract: exit only on errors.Is(err, ErrRolledBack) (the previous version
// is installed but the in-place restart returned); log any other error and keep starting: ErrRestoreFailed keeps
// pending.json so the next start retries, and a refused state directory leaves updates off until it is fixed.
func EarlyStart(ctx context.Context, restart func(context.Context) error, beforeRestart func()) error {
	return New(Deps{Restart: restart, BeforeRestart: beforeRestart}).EarlyStart(ctx)
}

func supported() error {
	if err := windowsbuild.RefuseUnsupportedWindows(); err != nil {
		return err
	}
	if usermode.Enabled() && !ownBinary() {
		return ErrUnsupported
	}
	if _, err := buildinfo.ReleaseRepository(); err != nil {
		return ErrNoSource
	}
	return nil
}

func newTUFSource(machineID string) (Source, error) {
	repository, err := buildinfo.ReleaseRepository()
	if err != nil {
		return nil, ErrNoSource
	}
	tufRoot := updatePath(tufName)
	for _, dir := range []string{filepath.Join(tufRoot, "index"), filepath.Join(tufRoot, "targets")} {
		if err := ensureStateDir(dir); err != nil {
			return nil, err
		}
	}
	deferral, err := releaseeligibility.NewFileStore(updatePath(deferralName))
	if err != nil {
		return nil, err
	}
	return TUFSource{RepositoryURL: repository, StateRoot: tufRoot, MachineID: machineID, Deferral: deferral}, nil
}

func verifyNative(ctx context.Context, path string, release Release) error {
	if err := nativesignature.New(nil).VerifyRelease(ctx, path, release.Platform, release.Architecture, release.AuthenticodeSigned); err != nil {
		return ErrInvalidRelease
	}
	return nil
}

func (u *Updater) binary() (string, error) {
	if u.deps.Binary != "" {
		return u.deps.Binary, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func (u *Updater) now() time.Time { return u.deps.Now().UTC() }

func (u *Updater) record(outcome Outcome) {
	outcome.At = u.now()
	if err := recordOutcome(outcome); err != nil {
		u.deps.Log.Warn("update outcome not recorded", "result", outcome.Result, "error", err)
	}
}

// Run is the periodic automatic check.
func (u *Updater) Run(ctx context.Context) error {
	if err := u.deps.Supported(); err != nil {
		u.deps.Log.Info("automatic updates are off on this computer", "reason", err.Error())
		return nil
	}
	if err := ensureStateDir(statedir.UpdateDir()); err != nil {
		return err
	}
	scheduler, err := autoupdate.New(autoupdate.Config{Check: u.automaticCheck, Interval: checkInterval, RetryLimit: checkInterval, Now: u.deps.Now, NextCheck: u.nextCheck})
	if err != nil {
		return err
	}
	u.scheduler.Store(scheduler)
	err = scheduler.Run(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func (u *Updater) nextCheck(now, next time.Time) time.Time {
	settings, err := LoadSettings(u.deps.AutomaticDefault)
	if err != nil || !settings.Enabled {
		return next
	}
	maintenance := settings.NextMaintenance(now.In(time.Local))
	if maintenance.After(now) && maintenance.Before(next) {
		return maintenance
	}
	return next
}

func (u *Updater) machineID(ctx context.Context) string {
	if u.deps.MachineID == nil {
		return ""
	}
	id, err := u.deps.MachineID(ctx)
	if err != nil || !releasepolicy.IsIdentifier(id) {
		return ""
	}
	return id
}

// automaticCheck is one scheduled check. It installs only on a running, signed-in machine, with automatic
// updates on, inside the maintenance window, for a version that never failed here, and after the host child has
// been idle (no SSH stream / file transfer) or BusyLimit passed.
func (u *Updater) automaticCheck(ctx context.Context) (autoupdate.Result, error) {
	version := u.deps.Version
	if u.deps.Eligible == nil || !u.deps.Eligible(ctx) { // unwired means not eligible (P7 review)
		return autoupdate.Result{Version: version, Deferred: true}, nil
	}
	machineID := u.machineID(ctx)
	if machineID == "" {
		return autoupdate.Result{Version: version, Deferred: true}, nil
	}
	settings, err := LoadSettings(u.deps.AutomaticDefault)
	if err != nil {
		return autoupdate.Result{}, err
	}
	// The window is decided before the release server is asked: a check that cannot resolve the release (offline)
	// leaves a due window pending for the retry instead of the next online check recording it as done (e2e S11/P3).
	due, err := u.startWindow(settings, version)
	if err != nil {
		return autoupdate.Result{}, err
	}
	word, err := u.askServer(ctx)
	if err != nil {
		return autoupdate.Result{}, err
	}
	if word.Version == "" || compareVersion(word.Version, version) <= 0 {
		// Also a server that went back: this computer never goes down by itself.
		u.forgetAvailable()
		return autoupdate.Result{Version: version}, u.endWindow(due, "no update available", settings, version)
	}
	// Below the server's minimum pb updates at once, whatever the setting and the window say.
	below, overdue := word.below(version, u.deps.Now())
	source, err := u.deps.NewSource(machineID)
	if err != nil {
		return autoupdate.Result{}, err
	}
	resolve := source.Resolve
	if below {
		resolve = source.ResolveManual // no cohort delay
	}
	release, found, err := resolved(ctx, resolve, word.Version)
	if reason := unavailableReason(err); reason != "" {
		u.forgetAvailable()
		u.unavailable.Store(reason)
		return autoupdate.Result{Version: version}, u.endWindow(due, err.Error(), settings, version)
	}
	if err != nil {
		return autoupdate.Result{}, err
	}
	if !found {
		u.forgetAvailable()
		return autoupdate.Result{Version: version}, u.endWindow(due, "no update available", settings, version)
	}
	u.available.Store(release.Version)
	u.unavailable.Store("")
	pruneBad(release.Version)
	if !due && !below { // also automatic updates off: Due is never true then
		return autoupdate.Result{Version: version}, nil
	}
	if bad, err := isBad(release.Version); err != nil {
		return autoupdate.Result{}, err
	} else if bad {
		u.deps.Log.Info("automatic update skipped: this version failed its health check here", "version", release.Version)
		return autoupdate.Result{Version: version}, u.endWindow(due, "the newer version failed its health check here", settings, version)
	}
	if !overdue {
		if idle, reason := u.waitIdle(ctx); !idle {
			u.record(Outcome{Result: "waiting", From: version, To: release.Version, Error: "waited " + u.deps.BusyLimit.String() + " for an open " + reason + " to end"})
			return autoupdate.Result{Version: version, Deferred: true}, nil
		}
	}
	if !below {
		if still, err := u.windowStillDue(version); err != nil || !still {
			return autoupdate.Result{Version: version}, err
		}
	}
	// Checked again after the download, under settingsLock through the swap (install). The download and verify take
	// minutes after waitIdle, so the host child is asked once more right before the swap (win-diff-3 F1b).
	// No drain fence as pre-L9 had: work admitted between this check and the restart (about restartDelay) is not cut,
	// because paperboatd's restart retires the old host child instead of killing it (L15 handover, fix/l15-handover:
	// TestPaperboatdUpdaterRestartRetiresTheHostChild), so that work finishes in the old generation.
	outcome, err := u.apply(ctx, source, release, overdue, func() (bool, error) {
		if overdue {
			return true, nil
		}
		if busy, reason, err := u.deps.Busy(ctx); err == nil && busy {
			if reason == "" {
				reason = "session" // as waitIdle says it
			}
			u.held.Store(reason)
			return false, &busyAtSwapError{reason: reason}
		}
		if below {
			return true, nil
		}
		return u.windowStillDue(version)
	})
	var busyAtSwap *busyAtSwapError
	if errors.As(err, &busyAtSwap) {
		u.record(Outcome{Result: "waiting", From: version, To: release.Version, Error: "an open " + busyAtSwap.reason + " began while the update downloaded"})
		return autoupdate.Result{Version: version, Deferred: true}, nil
	}
	if errors.Is(err, ErrInProgress) {
		return autoupdate.Result{Version: version, Deferred: true}, nil
	}
	if errors.Is(err, errWindowClosed) {
		return autoupdate.Result{Version: version}, nil
	}
	if err != nil {
		return autoupdate.Result{}, err
	}
	return autoupdate.Result{Version: outcome.To, Updated: true}, nil
}

// forgetAvailable: no newer version waits here (any more).
func (u *Updater) forgetAvailable() {
	u.available.Store("")
	u.unavailable.Store("")
	u.held.Store("")
}

// busyAtSwapError: the host child became busy while the automatic update downloaded; the window stays pending.
type busyAtSwapError struct{ reason string }

func (e *busyAtSwapError) Error() string {
	return "the host process became busy (" + e.reason + ") before the swap"
}

// startWindow reports whether the maintenance window is due for the running version and, when it is, records it
// pending: a window whose install did not finish (the release unreachable, busy, a failed apply) is retried at the
// next check until it installs or endWindow records it run.
func (u *Updater) startWindow(settings autoupdate.Preferences, version string) (bool, error) {
	path := updatePath(maintenanceName)
	state, err := autoupdate.LoadMaintenanceState(path)
	if err != nil {
		return false, err
	}
	now := u.deps.Now().In(time.Local)
	if due, err := settings.Due(path, now, state, version); err != nil || !due {
		return false, err
	}
	return true, autoupdate.SaveMaintenanceState(path, settings, now, true, version)
}

// endWindow records a due window with nothing to install (no newer release, or one that failed here) as run, and
// logs why, so a missed update can be explained from the log (smoke 1127 AU3/AU3M).
func (u *Updater) endWindow(due bool, reason string, settings autoupdate.Preferences, version string) error {
	if !due {
		return nil
	}
	u.deps.Log.Info("automatic update window recorded without installing", "reason", reason, "local_time", settings.LocalTime, "version", version)
	return autoupdate.SaveMaintenanceState(updatePath(maintenanceName), settings, u.deps.Now().In(time.Local), false, version)
}

// windowStillDue reloads the settings after the busy wait (up to BusyLimit): automatic updates switched off or
// retimed meanwhile (pb update settings) cancel this install, and the window is recorded run without it. Only the
// automatic path calls it; `pb update` (Now) ignores the setting.
func (u *Updater) windowStillDue(version string) (bool, error) {
	settings, err := LoadSettings(u.deps.AutomaticDefault)
	if err != nil {
		return false, err
	}
	state, err := autoupdate.LoadMaintenanceState(updatePath(maintenanceName))
	if err != nil {
		return false, err
	}
	if settings.MaintenanceDue(u.deps.Now().In(time.Local), state, version) {
		return true, nil
	}
	u.deps.Log.Info("automatic update cancelled: automatic updates were switched off or retimed while it waited", "enabled", settings.Enabled, "local_time", settings.LocalTime)
	return false, u.endWindow(true, "automatic updates switched off or retimed while it waited", settings, version)
}

// waitIdle waits while the host child reports busy, at most BusyLimit. A host child that does not answer is not
// busy: the update must still be able to repair a broken host.
func (u *Updater) waitIdle(ctx context.Context) (bool, string) {
	deadline := u.deps.Now().Add(u.deps.BusyLimit)
	for {
		busy, reason, err := u.deps.Busy(ctx)
		if err != nil || !busy {
			u.held.Store("")
			return true, ""
		}
		if reason == "" {
			reason = "session"
		}
		u.held.Store(reason)
		if !u.deps.Now().Before(deadline) {
			return false, reason
		}
		timer := time.NewTimer(u.deps.BusyPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, reason
		case <-timer.C:
		}
	}
}

// Now goes up to the version the server names (cohort delay bypassed, like `pb update`), without waiting for idle: the
// user asked, and terminals survive the restart. It never goes down (ToServer).
func (u *Updater) Now(ctx context.Context) (json.RawMessage, error) {
	ctx, cancel, source, err := u.startManual(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	word, err := u.askServer(ctx)
	if err != nil {
		return nil, err
	}
	return u.upTo(ctx, source, word)
}

func validRelease(release Release) error {
	if !validVersion(release.Version) || !releasepolicy.IsDigest(strings.ToLower(release.SHA256)) || release.Length < 1 || release.Length > maxBinaryBytes || release.Platform != runtime.GOOS || release.Architecture != runtime.GOARCH {
		return ErrInvalidRelease
	}
	return nil
}

// candidate is a staged, fully verified binary: version is what it reports (a release version, or the label of a
// supplied build) and sha256 is the digest of the staged bytes.
// overdue: the version it replaces is refused by the server already, so open transfers do not hold the swap.
type candidate struct {
	staged, version, sha256, source string
	overdue                         bool
}

// sourceSupplied marks an update installed from a file the administrator supplied.
const sourceSupplied = "supplied"

// apply installs a signed release: stage and verify the download, then install. stillDue is install's.
func (u *Updater) apply(ctx context.Context, source Source, release Release, overdue bool, stillDue func() (bool, error)) (Outcome, error) {
	return u.install(ctx, release.Version, stillDue, func(binary string) (candidate, error) {
		if err := validRelease(release); err != nil {
			return candidate{}, err
		}
		staged, err := u.stage(ctx, func() (io.ReadCloser, error) { return source.Fetch(ctx, release) }, release, filepath.Dir(binary))
		if err != nil {
			return candidate{}, err
		}
		if err := u.requireVersion(ctx, staged, release.Version); err != nil {
			os.Remove(staged)
			return candidate{}, err
		}
		return candidate{staged: staged, version: release.Version, sha256: release.SHA256, overdue: overdue}, nil
	})
}

// requireVersion runs the staged binary and requires it to report want: a binary that cannot even start, or reports
// another version, is never swapped in.
func (u *Updater) requireVersion(ctx context.Context, staged, want string) error {
	got, err := u.deps.VersionOf(ctx, staged)
	if err != nil {
		return err
	}
	if got != want {
		return fmt.Errorf("the downloaded binary reports version %q, not %s", got, want)
	}
	return nil
}

// install is the one install path of every update (automatic, `pb update`, a supplied build): stage via prepare
// (nothing installed is touched before the candidate is fully verified), keep the previous binary, record pending,
// replace the installed binary and schedule the restart. to is the version the outcome names until prepare knows it.
// stillDue (automatic updates only; nil for `pb update` and a supplied build) is asked once the candidate is staged,
// under settingsLock held through the swap: an opt-out saved before it stops the install (errWindowClosed), one
// saved after waits until the swap is done.
func (u *Updater) install(ctx context.Context, to string, stillDue func() (bool, error), prepare func(binary string) (candidate, error)) (Outcome, error) {
	if !u.mu.TryLock() {
		return Outcome{}, ErrInProgress
	}
	defer u.mu.Unlock()
	// A pending record means this start's confirmation has not finished (or is about to clear a stale one): replacing
	// pending.json and pb.previous now would be undone by it, leaving the new version with no rollback (P7 review).
	if _, err := os.Lstat(updatePath(pendingName)); err == nil {
		return Outcome{}, pendingInProgress()
	}
	release, err := u.lockInstall(ctx)
	if err != nil {
		return Outcome{}, err // nothing was attempted: the last update's record stays
	}
	defer func() { _ = release() }() // a failed close still drops the lock with the descriptor
	from := u.deps.Version
	var source, digest string // known once the candidate is staged
	fail := func(err error) (Outcome, error) {
		u.record(Outcome{Result: "failed", From: from, To: to, Error: err.Error(), Source: source, SHA256: digest})
		return Outcome{}, err
	}
	if u.deps.Restart == nil {
		return fail(ErrNoRestart)
	}
	if u.deps.RestartBlocked != nil {
		if err := u.deps.RestartBlocked(ctx); err != nil {
			return fail(err)
		}
	}
	if !validLabel(from) {
		return fail(fmt.Errorf("the running version %q cannot be recorded for a rollback", from))
	}
	binary, err := u.binary()
	if err != nil {
		return fail(err)
	}
	if err := u.deps.CheckBinary(binary); err != nil {
		return fail(fmt.Errorf("%w; run the Paperboat installer again as an administrator to make it updatable", err))
	}
	next, err := prepare(binary)
	if errors.Is(err, ErrNotNewer) {
		// Nothing was attempted (like Now's up_to_date): the last update's record stays, or status would call a
		// machine that runs its target a failed update.
		return Outcome{}, err
	}
	if err != nil {
		return fail(err)
	}
	to, source, digest = next.version, next.source, next.sha256
	defer os.Remove(next.staged) // a no-op after the swap renamed it
	if stillDue != nil {
		if !lockSettings() {
			return Outcome{}, ErrInProgress // a settings save holds it far past its few file writes: retry next check
		}
		defer unlockSettings()
		still, err := stillDue()
		if err != nil {
			return Outcome{}, err
		}
		if !still {
			return Outcome{}, errWindowClosed
		}
	}
	abortDrain, err := DrainForSwap(ctx, u.deps.Gate, from, to, digest, func(note string) { u.deps.Log.Info(note) })
	if next.overdue && ctx.Err() == nil && errors.Is(err, ErrGateDrainTimeout) {
		u.deps.Log.Warn("the server no longer accepts this version; updating without waiting longer for open transfers", "reason", err)
		err = nil
	}
	if err != nil {
		return fail(err)
	}
	swapped := false
	defer func() {
		if !swapped {
			abortDrain()
		}
	}()
	previousDigest, previousLength, err := savePrevious(binary)
	if err != nil {
		return fail(fmt.Errorf("keeping the previous version: %w", err))
	}
	pending := Pending{From: from, To: to, At: u.now(), SHA256: next.sha256, Source: next.source, PreviousSHA256: previousDigest, PreviousLength: previousLength, Baseline: u.baseline(ctx)}
	if err := writeJSON(pendingName, pending); err != nil {
		return fail(err)
	}
	// A killed pb install's mark would make the next start undo this update to that install's previous files: the
	// update supersedes the install (its own pending.json and pb.previous take over).
	if err := os.Remove(statedir.InstallPendingFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = removeState(pendingName)
		return fail(fmt.Errorf("clearing an interrupted install's mark: %w", err))
	}
	if err := swapStaged(ctx, next.staged, binary, from); err != nil {
		err = fmt.Errorf("replacing %s: %w", binary, err)
		if !binaryIntact(binary) {
			// Windows: both moves failed and the path is empty. Put the kept previous version back; if even that
			// fails, keep pending.json so the record of what happened survives (P7 review).
			if restoreErr := installBinary(context.WithoutCancel(ctx), PreviousBinary(), binary, previousLength, previousDigest, to); restoreErr != nil {
				return fail(errors.Join(err, ErrRestoreFailed, restoreErr))
			}
		}
		_ = removeState(pendingName)
		return fail(err)
	}
	swapped = true // the restart ends the drained worker; the next one serves transfers again
	outcome := Outcome{Result: "restarting", From: from, To: to, Source: source, SHA256: digest}
	u.record(outcome)
	outcome.At = u.now()
	u.deps.Log.Info("update installed; restarting", "from", from, "to", to)
	u.restartSoon()
	return outcome, nil
}

// pendingInProgress is ErrInProgress for an unconfirmed update: it names the version that is finishing, so `pb update`
// at once says what to wait for instead of a bare refusal (smoke 11-26: removed machine .8 to .9).
func pendingInProgress() error {
	pending, err := readPending()
	if err != nil || pending == nil {
		return ErrInProgress
	}
	return fmt.Errorf("%w: version %s is installed and being verified; run `pb update status` to follow it, and `pb update` again once it has finished", ErrInProgress, pending.To)
}

// installLockWait bounds the wait for a pb install or uninstall holding the install lock: one root install step
// (hostruntimecmd runServiceCommand bounds it at 10 min).
var installLockWait = 10 * time.Minute

// lockInstall takes the install lock that pb install and pb uninstall hold, so they never replace pb, its record or
// its service while this update does. A holder is waited for, at most installLockWait, saying once what it waits for.
func (u *Updater) lockInstall(ctx context.Context) (func() error, error) {
	if release, err := installlock.Try(); !errors.Is(err, installlock.ErrBusy) {
		return release, err
	}
	u.deps.Log.Info("waiting for another Paperboat install or uninstall that is finishing", "at_most", installLockWait)
	ctx, cancel := context.WithTimeout(ctx, installLockWait)
	defer cancel()
	return installlock.Wait(ctx)
}

// swapStaged is swapIn; tests replace it to fail half-way.
var swapStaged = swapIn

func (u *Updater) restartSoon() {
	restart, log := u.deps.Restart, u.deps.Log
	go func() {
		timer := time.NewTimer(restartDelay)
		<-timer.C
		u.beforeRestart()
		if err := restart(context.Background()); err != nil {
			// The new binary is installed and pending.json is written: the next start of paperboatd confirms it.
			log.Error("restart after the update failed; the new version starts with the next service start", "error", err)
		}
	}()
}

// stage downloads the release beside the installed binary (dir: same filesystem, so the swap is one rename) and
// verifies length, digest, executable format and native signature. It returns the verified file's path.
func (u *Updater) stage(ctx context.Context, fetch func() (io.ReadCloser, error), release Release, dir string) (string, error) {
	stream, err := fetch()
	if err != nil {
		return "", err
	}
	path, written, digest, err := writeTemp(dir, stagePattern, contextReader{ctx: ctx, reader: stream}, release.Length)
	// A close failure fails staging even after a good read: the download did not end cleanly.
	closeErr := stream.Close()
	if err == nil && closeErr != nil {
		os.Remove(path)
	}
	var closeFailed error
	if closeErr != nil {
		closeFailed = stagingError{dir: dir, cause: closeErr}
	}
	switch {
	case err == nil && closeErr == nil:
	case ctx.Err() != nil:
		return "", errors.Join(ctx.Err(), closeFailed)
	case errors.Is(err, errTooLarge):
		return "", errors.Join(ErrInvalidRelease, closeFailed)
	default:
		return "", stagingError{dir: dir, cause: errors.Join(err, closeErr)}
	}
	if written != release.Length || !strings.EqualFold(digest, release.SHA256) {
		os.Remove(path)
		return "", ErrInvalidRelease
	}
	if err := u.deps.Validate(path, release.Platform, release.Architecture); err != nil {
		os.Remove(path)
		return "", ErrInvalidRelease
	}
	if err := u.deps.Verify(ctx, path, release); err != nil {
		os.Remove(path)
		return "", ErrInvalidRelease
	}
	return path, nil
}

// stagingError names the failed step and keeps its causes for errors.Is, but not their text: a source's read or
// close error may carry private detail.
type stagingError struct {
	dir   string
	cause error
}

func (e stagingError) Error() string {
	return "staging the download in " + e.dir + " failed; retry the update, and check free space there if it fails again"
}
func (e stagingError) Unwrap() error { return e.cause }

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// ConfirmOrRollback finishes an update recorded in pending.json: success once the host child answers within
// ReadyLimit and stays ready for StabilityWindow (one poll that finds it not ready is a failure: a deliberate host
// stop within that minute of an update is rolled back too), otherwise restore pb.previous, mark the version bad and restart.
func (u *Updater) ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error {
	if u.deps.Supported() != nil {
		return nil // user mode or no release source: no update can be pending
	}
	if err := u.checkExistingStateDir(); err != nil {
		u.deps.Log.Error("update state refused; updates stay off until it is fixed", "error", err)
		return err
	}
	// apply must not replace pending.json or pb.previous while this start confirms or rolls back (P7 review).
	u.mu.Lock()
	defer u.mu.Unlock()
	binary, err := u.binary()
	if err != nil {
		return err
	}
	cleanupReplaced(binary)
	pending, err := readPending()
	if err != nil {
		// An unreadable record cannot be acted on; drop it rather than block every start.
		_ = removeState(pendingName)
		u.record(Outcome{Result: "failed", From: u.deps.Version, Error: "the pending update record was unreadable: " + err.Error()})
		return err
	}
	if pending == nil {
		return nil
	}
	if u.deps.Version != pending.To {
		// The new binary is not what runs: the replace did not happen, or a rollback finished before the record
		// was cleared.
		_ = removeState(pendingName)
		u.record(Outcome{Result: "failed", From: pending.From, To: pending.To, Source: pending.Source, SHA256: pending.SHA256, Error: "version " + pending.To + " did not start; " + u.deps.Version + " is running"})
		return nil
	}
	if pending.Starts >= rollbackStarts {
		// EarlyStart was not called (or its rollback failed): do it now.
		return u.rollback(ctx, binary, *pending, fmt.Sprintf("version %s stopped before it was healthy", pending.To), true)
	}
	// Offline by choice: no host child will start, so there is nothing to wait for (the admin socket serves).
	if _, err := os.Lstat(statedir.OfflineFile()); err == nil {
		return u.confirm(*pending, "confirmed while offline")
	}
	pending.Deadline = u.now().Add(u.deps.ReadyLimit + u.deps.StabilityWindow)
	if err := writeJSON(pendingName, pending); err != nil {
		u.deps.Log.Warn("pending update deadline not recorded", "error", err)
	}
	reason := "the host process did not become ready within " + u.deps.ReadyLimit.String()
	signedOut := false
	if u.waitReady(ctx, ready) {
		if !u.waitStable(ctx, ready) {
			reason = "the host process stopped within " + u.deps.StabilityWindow.String() + " of becoming ready"
		} else if reason, signedOut = u.settle(ctx, *pending); reason == "" {
			return u.confirm(*pending, "update confirmed")
		}
	}
	if ctx.Err() != nil {
		// An orderly stop (reboot, service stop) is not an early death: clear this start's count so the next start
		// confirms again instead of rolling back a healthy version (P7 review).
		pending.Starts = 0
		if err := writeJSON(pendingName, pending); err != nil {
			u.deps.Log.Warn("pending update start count not reset", "error", err)
		}
		return ctx.Err()
	}
	if u.deps.HostFailure != nil {
		if failure := u.deps.HostFailure(); failure != "" {
			reason += "; " + failure
		}
	}
	// A lost sign-in alone still rolls back, but never marks the release bad: an account change would block it for good.
	return u.rollback(ctx, binary, *pending, reason, !signedOut)
}

func (u *Updater) confirm(pending Pending, message string) error {
	if err := removeState(pendingName); err != nil {
		return err
	}
	u.record(Outcome{Result: "updated", From: pending.From, To: pending.To, Source: pending.Source, SHA256: pending.SHA256})
	u.deps.Log.Info(message, "from", pending.From, "to", pending.To)
	return nil
}

// EarlyStart counts this start of a pending update and rolls back at the second one (see package EarlyStart).
func (u *Updater) EarlyStart(ctx context.Context) error {
	if u.deps.Supported() != nil {
		return nil
	}
	if err := u.checkExistingStateDir(); err != nil {
		u.deps.Log.Error("update state refused; updates stay off until it is fixed", "error", err)
		return err
	}
	pending, err := readPending()
	if err != nil || pending == nil || pending.To != u.deps.Version {
		return nil // ConfirmOrRollback reports an unreadable record and clears a stale one
	}
	pending.Starts++
	if err := writeJSON(pendingName, pending); err != nil {
		// A count that cannot be kept never reaches rollbackStarts, so a crashing binary would restart forever.
		u.deps.Log.Error("pending update start count not recorded; restoring the previous version", "error", err)
	} else if pending.Starts < rollbackStarts {
		return nil
	}
	binary, err := u.binary()
	if err != nil {
		return err
	}
	return u.rollback(ctx, binary, *pending, fmt.Sprintf("version %s stopped before it was healthy", pending.To), true)
}

// checkExistingStateDir proves root/update is the service's own before anything in it is read; a missing one has
// nothing pending.
func (u *Updater) checkExistingStateDir() error {
	if _, err := os.Lstat(statedir.UpdateDir()); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return checkStateChain(statedir.UpdateDir())
}

func (u *Updater) beforeRestart() {
	if u.deps.BeforeRestart != nil {
		u.deps.BeforeRestart()
	}
}

func (u *Updater) waitReady(ctx context.Context, ready func(context.Context) bool) bool {
	if ready == nil {
		u.deps.Log.Error("no host readiness check was given; the pending update rolls back")
		return false
	}
	deadline, last := u.deps.Now().Add(u.deps.ReadyLimit), u.deps.Now()
	for {
		paused := u.paused()
		callCtx, cancel := context.WithTimeout(ctx, readyCallTimeout)
		ok := ready(callCtx)
		cancel()
		if ok {
			return true
		}
		now := u.deps.Now()
		if paused || u.paused() {
			deadline = deadline.Add(now.Sub(last)) // down on purpose: the limit does not run
		}
		last = now
		if ctx.Err() != nil || !u.deps.Now().Before(deadline) {
			return false
		}
		timer := time.NewTimer(u.deps.ReadyPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}

func (u *Updater) paused() bool { return u.deps.Paused != nil && u.deps.Paused() }

// waitStable reports whether ready keeps answering true for the whole StabilityWindow after the ready line. ready is
// the host child's current state, so a child that died and was restarted answers false until it is ready again.
func (u *Updater) waitStable(ctx context.Context, ready func(context.Context) bool) bool {
	deadline, last := u.deps.Now().Add(u.deps.StabilityWindow), u.deps.Now()
	for {
		timer := time.NewTimer(u.deps.StabilityPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		paused := u.paused() // sampled before and after ready: a pause that ends between the two still counts
		callCtx, cancel := context.WithTimeout(ctx, readyCallTimeout)
		ok := ready(callCtx)
		cancel()
		now := u.deps.Now()
		if !ok {
			if !paused && !u.paused() {
				return false
			}
			deadline = deadline.Add(now.Sub(last)) // down on purpose: the window does not run
		}
		last = now
		if ok && !now.Before(deadline) {
			return true
		}
	}
}

// rollback restores pb.previous. A release is marked bad first (unless !bad), so a crash at any later step never
// retries it. A supplied build is not: bad.json only gates the automatic updater, which never installs supplied bytes, and an
// unreleased label marked bad would block the real release of that version.
//
// It never waits for the install lock: a pb install holding it waits for this very start to report ready. Held, pb
// install or uninstall is replacing pb right now and supersedes the update; pending.json stays for the next start.
func (u *Updater) rollback(ctx context.Context, binary string, pending Pending, reason string, bad bool) error {
	release, err := installlock.Try()
	if err != nil {
		u.deps.Log.Warn("update failed; the previous version is restored at the next start", "to", pending.To, "reason", reason, "error", err)
		return err
	}
	defer func() { _ = release() }() // a failed close still drops the lock with the descriptor

	output := failedVersionOutput(ctx) // read before this rollback's own log lines join it
	u.deps.Log.Warn("update failed; restoring the previous version", "from", pending.From, "to", pending.To, "reason", reason)
	if bad && pending.Source != sourceSupplied {
		if err := markBad(pending.To); err != nil {
			u.deps.Log.Warn("failed version not recorded", "version", pending.To, "error", err)
		}
	}
	if err := installBinary(ctx, PreviousBinary(), binary, pending.PreviousLength, pending.PreviousSHA256, pending.To); err != nil {
		// Keep pending: the next start tries again (Starts keeps growing, so it rolls back at once).
		u.record(Outcome{Result: "failed", From: pending.From, To: pending.To, Source: pending.Source, SHA256: pending.SHA256, Error: reason + "; " + ErrRestoreFailed.Error() + ": " + err.Error(), Output: output})
		return errors.Join(ErrRestoreFailed, err)
	}
	if err := removeState(pendingName); err != nil {
		u.deps.Log.Warn("pending update record not removed", "error", err)
	}
	u.record(Outcome{Result: "rolled_back", From: pending.From, To: pending.To, Source: pending.Source, SHA256: pending.SHA256, Error: reason, Output: output})
	if u.deps.Restart == nil {
		return errors.Join(ErrRolledBack, ErrNoRestart)
	}
	u.beforeRestart()
	if err := u.deps.Restart(ctx); err != nil {
		return errors.Join(ErrRolledBack, err)
	}
	return ErrRolledBack
}

// State is OpUpdateState's result.
func (u *Updater) State() (json.RawMessage, error) {
	state := Status{Version: u.deps.Version, Supported: true}
	if err := u.deps.Supported(); err != nil {
		state.Supported, state.Reason = false, err.Error()
	}
	var errs []error
	pending, err := readPending()
	errs = append(errs, err)
	state.Pending = pending
	last, err := readLast()
	errs = append(errs, err)
	state.Last = last
	if last != nil && last.Result == "updated" && last.To == u.deps.Version {
		state.Previous = last.From
	}
	bad, err := readBad()
	errs = append(errs, err)
	state.Bad = bad.Versions
	settings, err := LoadSettings(u.deps.AutomaticDefault)
	errs = append(errs, err)
	state.Automatic = err == nil && settings.Enabled
	if err == nil {
		state.LocalTime = settings.LocalTime
		if settings.Enabled {
			state.NextMaintenance = settings.NextMaintenance(u.deps.Now().In(time.Local))
		}
	}
	state.Available, state.Held = loaded(&u.available), loaded(&u.held)
	word, _ := keptWord(u.server())
	state.ServerVersion = word.Version
	state.State = u.stateWord(state, word)
	if scheduler := u.scheduler.Load(); scheduler != nil {
		observed := scheduler.Snapshot()
		state.LastCheck, state.NextCheck, state.LastFailure = observed.CheckedAt, observed.NextCheckAt, observed.Failure
	}
	data, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	// Partial state is still useful to pb status; the first error is returned beside it.
	return data, errors.Join(errs...)
}

// LoadSettings reads root/update/settings.json (automatic on/off and the maintenance time).
func LoadSettings(automaticDefault bool) (autoupdate.Preferences, error) {
	return autoupdate.LoadPreferences(updatePath(settingsName), automaticDefault)
}

// UpdateSettings is the one writer of root/update/settings.json (paperboatd's OpUpdateSettings): it loads the
// settings (automaticDefault when the file is missing), lets change edit them and saves the result, all under
// settingsLock, so concurrent changes (pb update settings --auto and --time) both land and an automatic install's
// recheck and swap never interleave with one. A change error is returned as is and nothing is saved. The saved
// settings anchor the maintenance window.
func UpdateSettings(automaticDefault bool, change func(*autoupdate.Preferences) error) error {
	if !lockSettings() {
		return fmt.Errorf("saving the update settings: %w", ErrSettingsBusy)
	}
	defer unlockSettings()
	if err := ensureStateDir(statedir.UpdateDir()); err != nil {
		return err
	}
	path := updatePath(settingsName)
	previous, previousErr := autoupdate.LoadPreferences(path, false) // missing: off, so the first save anchors
	settings, err := LoadSettings(automaticDefault)
	if err != nil {
		return err
	}
	if err := change(&settings); err != nil {
		return err
	}
	if err := autoupdate.SavePreferences(path, settings); err != nil {
		return err
	}
	updater := currentOrDefault()
	updater.anchorWindow(previousErr == nil && previous.Enabled && previous.LocalTime == settings.LocalTime, settings)
	if scheduler := updater.scheduler.Load(); scheduler != nil {
		scheduler.Wake() // a new window or switch applies now, not at the next jittered check
	}
	return nil
}

// settingsLock orders a settings save against the end of an automatic install (recheck, then swap): the opt-out is
// either seen by the recheck or saved after the swap. Held for file writes only, never across the download.
var settingsLock = make(chan struct{}, 1)

// settingsWait bounds every wait for settingsLock, so a settings save never hangs (a var for tests). Well under
// pb update settings' 30 s request timeout (cli/cmd/pb/update_settings.go), so the user sees ErrSettingsBusy.
var settingsWait = 10 * time.Second

func lockSettings() bool {
	timer := time.NewTimer(settingsWait)
	defer timer.Stop()
	select {
	case settingsLock <- struct{}{}:
		return true
	case <-timer.C:
		return false
	}
}

func unlockSettings() { <-settingsLock }

// anchorWindow records the window the running version was last kept through when automatic updates are switched on
// or retimed, or when no record for this version exists, so the next window is the first one due (the time pb update
// settings reports). Without it the first check that reached the window logic after the window (the release server
// unreachable at the window, e2e S11/P3; a machine asleep across it, smoke 1127 AU3) found no record, read the
// version as chosen outside a window and marked the missed window done; and a retime to a time already passed today
// installed at once. Settings that change neither keep the record, so a missed window stays due. A failure is
// logged, not returned: settings.json is saved, and the check records the window itself.
func (u *Updater) anchorWindow(unchanged bool, settings autoupdate.Preferences) {
	if !settings.Enabled {
		return
	}
	path, version := updatePath(maintenanceName), u.deps.Version
	state, err := autoupdate.LoadMaintenanceState(path)
	if err == nil && state.Active == version && state.LocalTime == settings.LocalTime && (unchanged || state.Pending) {
		return
	}
	if err == nil {
		err = autoupdate.SaveMaintenanceState(path, settings, u.deps.Now().In(time.Local), false, version)
	}
	if err != nil {
		u.deps.Log.Warn("automatic update window not recorded at settings change", "error", err)
		return
	}
	u.deps.Log.Info("automatic update window recorded at settings change", "local_time", settings.LocalTime)
}

// cohortID is a random root-owned identifier for rollout cohort selection when no machine ID is known (signed
// out); `pb update` must still work then.
func cohortID() (string, error) {
	data, err := statedir.ReadRootFile(updatePath(cohortName), 256)
	if err == nil {
		if id := strings.TrimSpace(string(data)); releasepolicy.IsIdentifier(id) {
			return id, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	id := "c" + hex.EncodeToString(raw[:])
	return id, statedir.WriteRootFile(updatePath(cohortName), []byte(id))
}
