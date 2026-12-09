// Package rootupdate is paperboatd's updater (ARCH-SIMPLIFY 1.7, contract part P7). It runs inside the one root /
// SYSTEM service:
//
//   - discover and download the release with the signed-metadata (TUF) code (tuf.go), verify length, digest,
//     executable format and the native signature in root/update before anything installed is touched;
//   - keep the running binary as statedir.UpdateDir()/pb.previous, record update/pending.json, replace the installed
//     binary (Unix: same-directory temp + fsync + rename; Windows: move the running pb.exe aside, move the new one
//     in), and exit with RestartExitCode so the service manager starts the new binary;
//   - on the next start ConfirmOrRollback waits for the host child to answer; if it does not, it restores
//     pb.previous, marks the version bad (never installed again automatically) and restarts.
//
// No caller can supply a path, URL or version: the release source is the binary's own build
// (buildinfo.ReleaseRepository) and the installed binary is the running executable. The sessions child is never
// stopped by an update, so terminals survive; the connection drops for a few seconds.
package rootupdate

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/nativesignature"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/shared/releasepolicy"
)

// RestartExitCode is the status paperboatd exits with to be started again on the new (or restored) binary:
// systemd Restart=always and launchd KeepAlive restart on any exit; Windows SCM recovery acts on a non-zero exit.
const RestartExitCode = 75

const (
	defaultBusyLimit  = 30 * time.Minute
	defaultBusyPoll   = 30 * time.Second
	defaultReadyLimit = 90 * time.Second
	defaultReadyPoll  = 2 * time.Second
	manualTimeout     = 15 * time.Minute
	restartDelay      = time.Second // lets the admin answer to OpUpdateNow reach the CLI before the exit
	readyCallTimeout  = 10 * time.Second
	// maxStarts: a new binary that keeps restarting before it is healthy is rolled back on the next start.
	maxStarts = 3
)

var (
	ErrUnsupported   = errors.New("unavailable: the service does not run as root")
	ErrNoSource      = errors.New("unavailable: this build has no official release source")
	ErrInProgress    = errors.New("an update is already in progress")
	ErrNotRunning    = errors.New("the updater is not running")
	ErrRolledBack    = errors.New("the update failed its health check and the previous version was restored")
	errRestoreFailed = errors.New("the previous version could not be restored")
)

// Source discovers and fetches the signed release (TUFSource in production).
type Source interface {
	Resolve(context.Context) (Release, bool, error)
	ResolveManual(context.Context) (Release, bool, error)
	Fetch(context.Context, Release) (io.ReadCloser, error)
}

// Deps is what paperboatd (P2 Unix, P6 Windows) gives the updater. Zero values take the production defaults.
type Deps struct {
	// Version is the running version (default buildinfo.Version).
	Version string
	// Binary is the installed executable this process runs (default os.Executable with links resolved). paperboatd
	// is started by its unit from the fixed install path, so this is /usr/local/bin/pb or the installed pb.exe.
	Binary string
	// MachineID is the machine's ID from the host child's identity; "" when signed out. Used for rollout cohorts.
	MachineID func(context.Context) (string, error)
	// Eligible reports a running, signed-in machine (host child running and signed in). The automatic updater acts
	// only then (user decision 2026-12-07); `pb update` (Now) works regardless.
	Eligible func(context.Context) bool
	// Busy reports an open SSH stream or file transfer (default HostBusy(LoginUserSID): GET /v1/local/busy).
	Busy BusyFunc
	// LoginUserSID is the login user's SID on Windows (the account allowed to serve the work pipe).
	LoginUserSID string
	// AutomaticDefault is the automatic-update setting when root/update/settings.json does not exist.
	AutomaticDefault bool
	Log              *slog.Logger

	// Test seams.
	NewSource  func(machineID string) (Source, error)
	Verify     func(ctx context.Context, path string, release Release) error
	Exit       func(code int)
	Now        func() time.Time
	BusyLimit  time.Duration
	BusyPoll   time.Duration
	ReadyLimit time.Duration
	ReadyPoll  time.Duration
	// Supported overrides the root / release-source check (tests).
	Supported func() error
}

// Updater is one paperboatd's updater. The package functions use the one Run installed.
type Updater struct {
	deps      Deps
	mu        sync.Mutex
	available atomic.Value // string: newest signed version seen by the last check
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
	if deps.NewSource == nil {
		deps.NewSource = newTUFSource
	}
	if deps.Verify == nil {
		deps.Verify = verifyNative
	}
	if deps.Exit == nil {
		deps.Exit = os.Exit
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
	current.Store(updater)
	return updater.Run(ctx)
}

// Now is OpUpdateNow: check for the signed release now and apply it. On success paperboatd exits shortly after
// the answer is returned and the service manager starts the new binary.
func Now(ctx context.Context) (json.RawMessage, error) {
	updater := current.Load()
	if updater == nil {
		return nil, ErrNotRunning
	}
	return updater.Now(ctx)
}

// State is OpUpdateState.
func State() (json.RawMessage, error) { return currentOrDefault().State() }

// ConfirmOrRollback is called once at paperboatd start, after the host child was started. ready reports whether
// the host child answers on the work socket.
func ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error {
	return currentOrDefault().ConfirmOrRollback(ctx, ready)
}

func supported() error {
	if usermode.Enabled() {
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
		if err := os.MkdirAll(dir, 0o700); err != nil {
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
	if err := binarytarget.Validate(path, release.Platform, release.Architecture); err != nil {
		return ErrInvalidRelease
	}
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
	if err := os.MkdirAll(statedir.UpdateDir(), 0o700); err != nil {
		return err
	}
	scheduler, err := autoupdate.New(autoupdate.Config{Check: u.automaticCheck, Now: u.deps.Now, NextCheck: u.nextCheck})
	if err != nil {
		return err
	}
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
	if u.deps.Eligible != nil && !u.deps.Eligible(ctx) {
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
	source, err := u.deps.NewSource(machineID)
	if err != nil {
		return autoupdate.Result{}, err
	}
	release, found, err := source.Resolve(ctx)
	if err != nil {
		return autoupdate.Result{}, err
	}
	if !found || compareVersion(release.Version, version) <= 0 {
		u.available.Store("")
		return autoupdate.Result{Version: version}, nil
	}
	u.available.Store(release.Version)
	if !settings.Enabled {
		return autoupdate.Result{Version: version}, nil
	}
	if bad, err := isBad(release.Version); err != nil {
		return autoupdate.Result{}, err
	} else if bad {
		u.deps.Log.Info("automatic update skipped: this version failed its health check here", "version", release.Version)
		return autoupdate.Result{Version: version}, nil
	}
	maintenancePath := updatePath(maintenanceName)
	state, err := autoupdate.LoadMaintenanceState(maintenancePath)
	if err != nil {
		return autoupdate.Result{}, err
	}
	localNow := u.deps.Now().In(time.Local)
	due, err := settings.Due(maintenancePath, localNow, state, version)
	if err != nil || !due {
		return autoupdate.Result{Version: version}, err
	}
	// Pending: a window whose install did not finish is retried at the next check.
	if err := autoupdate.SaveMaintenanceState(maintenancePath, settings, localNow, true, version); err != nil {
		return autoupdate.Result{}, err
	}
	if idle, reason := u.waitIdle(ctx); !idle {
		u.record(Outcome{Result: "waiting", From: version, To: release.Version, Error: "waited " + u.deps.BusyLimit.String() + " for an open " + reason + " to end"})
		return autoupdate.Result{Version: version, Deferred: true}, nil
	}
	outcome, err := u.apply(ctx, source, release)
	if err != nil {
		return autoupdate.Result{}, err
	}
	return autoupdate.Result{Version: outcome.To, Updated: true}, nil
}

// waitIdle waits while the host child reports busy, at most BusyLimit. A host child that does not answer is not
// busy: the update must still be able to repair a broken host.
func (u *Updater) waitIdle(ctx context.Context) (bool, string) {
	deadline := u.deps.Now().Add(u.deps.BusyLimit)
	for {
		busy, reason, err := u.deps.Busy(ctx)
		if err != nil || !busy {
			return true, ""
		}
		if reason == "" {
			reason = "session"
		}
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

// Now applies the newest signed release (cohort delay bypassed, like `pb update`), without waiting for idle: the
// user asked, and terminals survive the restart.
func (u *Updater) Now(ctx context.Context) (json.RawMessage, error) {
	if err := u.deps.Supported(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, manualTimeout)
	defer cancel()
	if err := os.MkdirAll(statedir.UpdateDir(), 0o700); err != nil {
		return nil, err
	}
	machineID := u.machineID(ctx)
	if machineID == "" {
		id, err := cohortID()
		if err != nil {
			return nil, err
		}
		machineID = id
	}
	source, err := u.deps.NewSource(machineID)
	if err != nil {
		return nil, err
	}
	release, found, err := source.ResolveManual(ctx)
	if err != nil {
		u.record(Outcome{Result: "failed", From: u.deps.Version, Error: err.Error()})
		return nil, err
	}
	if !found || compareVersion(release.Version, u.deps.Version) <= 0 {
		u.available.Store("")
		outcome := Outcome{Result: "up_to_date", From: u.deps.Version, At: u.now()}
		return json.Marshal(outcome)
	}
	u.available.Store(release.Version)
	outcome, err := u.apply(ctx, source, release)
	if err != nil {
		return nil, err
	}
	return json.Marshal(outcome)
}

func validRelease(release Release) error {
	if !validVersion(release.Version) || !releasepolicy.IsDigest(strings.ToLower(release.SHA256)) || release.Length < 1 || release.Length > maxBinaryBytes || release.Platform != runtime.GOOS || release.Architecture != runtime.GOARCH {
		return ErrInvalidRelease
	}
	return nil
}

// apply downloads, verifies, keeps the previous binary, records pending, replaces the installed binary and
// schedules the restart. Nothing installed is touched before the download is fully verified.
func (u *Updater) apply(ctx context.Context, source Source, release Release) (Outcome, error) {
	if !u.mu.TryLock() {
		return Outcome{}, ErrInProgress
	}
	defer u.mu.Unlock()
	from := u.deps.Version
	fail := func(err error) (Outcome, error) {
		u.record(Outcome{Result: "failed", From: from, To: release.Version, Error: err.Error()})
		return Outcome{}, err
	}
	if err := validRelease(release); err != nil {
		return fail(err)
	}
	binary, err := u.binary()
	if err != nil {
		return fail(err)
	}
	staged, err := u.stage(ctx, source, release)
	if err != nil {
		return fail(err)
	}
	defer os.Remove(staged)
	previousDigest, previousLength, err := savePrevious(binary)
	if err != nil {
		return fail(fmt.Errorf("keeping the previous version: %w", err))
	}
	pending := Pending{From: from, To: release.Version, At: u.now(), SHA256: release.SHA256, PreviousSHA256: previousDigest, PreviousLength: previousLength}
	if err := writeJSON(pendingName, pending); err != nil {
		return fail(err)
	}
	if err := installBinary(staged, binary, release.Length, release.SHA256); err != nil {
		_ = removeState(pendingName)
		return fail(fmt.Errorf("replacing %s: %w", binary, err))
	}
	outcome := Outcome{Result: "restarting", From: from, To: release.Version}
	u.record(outcome)
	outcome.At = u.now()
	u.deps.Log.Info("update installed; restarting", "from", from, "to", release.Version)
	u.restartSoon()
	return outcome, nil
}

func (u *Updater) restartSoon() {
	exit := u.deps.Exit
	go func() {
		timer := time.NewTimer(restartDelay)
		<-timer.C
		exit(RestartExitCode)
	}()
}

// stage downloads the release into root/update and verifies length, digest, executable format and native
// signature. It returns the verified file's path.
func (u *Updater) stage(ctx context.Context, source Source, release Release) (string, error) {
	stream, err := source.Fetch(ctx, release)
	if err != nil {
		return "", err
	}
	defer stream.Close()
	path, written, digest, err := writeTemp(statedir.UpdateDir(), "."+stagedName+"-*", contextReader{ctx: ctx, reader: stream}, release.Length)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrInvalidRelease
	}
	if written != release.Length || !strings.EqualFold(digest, release.SHA256) {
		os.Remove(path)
		return "", ErrInvalidRelease
	}
	if err := u.deps.Verify(ctx, path, release); err != nil {
		os.Remove(path)
		return "", ErrInvalidRelease
	}
	return path, nil
}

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
// ReadyLimit, otherwise restore pb.previous, mark the version bad and restart.
func (u *Updater) ConfirmOrRollback(ctx context.Context, ready func(context.Context) bool) error {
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
		u.record(Outcome{Result: "failed", From: pending.From, To: pending.To, Error: "version " + pending.To + " did not start; " + u.deps.Version + " is running"})
		return nil
	}
	pending.Starts++
	if err := writeJSON(pendingName, pending); err != nil {
		u.deps.Log.Warn("pending update start count not recorded", "error", err)
	}
	if pending.Starts > maxStarts {
		return u.rollback(binary, *pending, fmt.Sprintf("version %s restarted %d times before it was healthy", pending.To, pending.Starts-1))
	}
	if u.waitReady(ctx, ready) {
		if err := removeState(pendingName); err != nil {
			return err
		}
		u.record(Outcome{Result: "updated", From: pending.From, To: pending.To})
		u.deps.Log.Info("update confirmed", "from", pending.From, "to", pending.To)
		return nil
	}
	if ctx.Err() != nil {
		// paperboatd is stopping; the next start decides (Starts bounds the retries).
		return ctx.Err()
	}
	return u.rollback(binary, *pending, "the host process did not become ready within "+u.deps.ReadyLimit.String())
}

func (u *Updater) waitReady(ctx context.Context, ready func(context.Context) bool) bool {
	if ready == nil {
		return false
	}
	deadline := u.deps.Now().Add(u.deps.ReadyLimit)
	for {
		callCtx, cancel := context.WithTimeout(ctx, readyCallTimeout)
		ok := ready(callCtx)
		cancel()
		if ok {
			return true
		}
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

// rollback restores pb.previous. The version is marked bad first, so a crash at any later step never retries it.
func (u *Updater) rollback(binary string, pending Pending, reason string) error {
	u.deps.Log.Warn("update failed; restoring the previous version", "from", pending.From, "to", pending.To, "reason", reason)
	if err := markBad(pending.To); err != nil {
		u.deps.Log.Warn("failed version not recorded", "version", pending.To, "error", err)
	}
	if err := installBinary(PreviousBinary(), binary, pending.PreviousLength, pending.PreviousSHA256); err != nil {
		// Keep pending: the next start tries again (Starts keeps growing, so it rolls back at once).
		u.record(Outcome{Result: "failed", From: pending.From, To: pending.To, Error: reason + "; " + errRestoreFailed.Error() + ": " + err.Error()})
		return errors.Join(errRestoreFailed, err)
	}
	if err := removeState(pendingName); err != nil {
		u.deps.Log.Warn("pending update record not removed", "error", err)
	}
	u.record(Outcome{Result: "rolled_back", From: pending.From, To: pending.To, Error: reason})
	u.deps.Exit(RestartExitCode)
	return ErrRolledBack
}

// State is OpUpdateState's result.
func (u *Updater) State() (json.RawMessage, error) {
	state := State{Version: u.deps.Version, Supported: true}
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
	if available, ok := u.available.Load().(string); ok {
		state.Available = available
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

// SaveSettings writes root/update/settings.json. Callers are paperboatd's admin handlers only.
func SaveSettings(settings autoupdate.Preferences) error {
	if err := os.MkdirAll(statedir.UpdateDir(), 0o700); err != nil {
		return err
	}
	return autoupdate.SavePreferences(updatePath(settingsName), settings)
}

// SetChannel is OpSetChannel. The signed index has one fixed target (stable); any other name is refused.
func SetChannel(channel string) error {
	if channel != "stable" {
		return fmt.Errorf("unknown update channel %q: only stable is published", channel)
	}
	return nil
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
