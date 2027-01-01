// Package hostruntimecmd is the commands behind the installed service: pairing a machine, installing it and running
// paperboatd.
package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/diskspace"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/autoupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installlock"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineservices"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// paperboatd is the one service's OS-neutral logic: the admin operations
// (adminapi.Supervisor), the host child's state machine (start, restart with backoff, offline, held by an admin
// operation), and the order of reset and set-user. Everything that touches the operating system or the login
// user's files goes through supervisor.Platform: paperboatd_unix.go on Linux and macOS, paperboatd_windows.go on Windows.

// userDirLimit bounds one `__userdir` child (a var so a Windows test can shorten it).
var userDirLimit = 5 * time.Minute

const (
	paperboatdExitConfig = 78 // sysexits EX_CONFIG: the environment or state is wrong, not the machine
	// hostStopLimit bounds a host child's drain before it is killed.
	hostStopLimit = 60 * time.Second
	// installRestartWindow bounds how long the installer's restart marker counts: a stale one never turns a later stop
	// into a handover.
	installRestartWindow = time.Minute
	// hostStableAfter: a host child that ran this long before ending starts again after the shortest wait.
	hostStableAfter = time.Minute
	// SupervisedEnv tells a child it was started by paperboatd (it must not start a supervisor of its own).
	SupervisedEnv = "PAPERBOAT_SUPERVISED"
	// LoginUserEnv and ControlURLEnv are set from the install record for every child.
	LoginUserEnv  = "PAPERBOAT_LOGIN_USER"
	ControlURLEnv = "PAPERBOAT_CONTROL_URL"
)

// HostEnrollment is what paperboatd writes to the host child's stdin on its first start when the deployment
// supplied a one-shot enrollment credential (a container): JSON, then stdin closes. The host child reads it.
type HostEnrollment struct {
	Credential string `json:"enrollment_credential"`
	MachineID  string `json:"machine_id,omitempty"` // PAPERBOAT_MACHINE_ID: refuse a state enrolled as another machine
	Name       string `json:"name,omitempty"`       // the name pb pair --name chose (Windows); empty: the host's name
}

// errUnavailableUserMode answers root-only operations when paperboatd is not root.
var errUnavailableUserMode = adminapi.ErrNotRoot

// errPaperboatdRefused marks a start the machine's owner has to fix (an install, a setting, a second start).
var errPaperboatdRefused = errors.New("paperboatd refused to start")

type paperboatdRefusal string

func (e paperboatdRefusal) Error() string { return string(e) }
func (paperboatdRefusal) Unwrap() error   { return errPaperboatdRefused }

type paperboatd struct {
	platform       supervisor.Platform
	container      bool
	stdout, stderr io.Writer

	backoffMin, backoffMax time.Duration
	// readyWarnAfter: a running host child that has not said "ready" by then is logged once (nothing else would say so).
	readyWarnAfter time.Duration
	now            func() time.Time

	mu     sync.Mutex
	record statedir.Install
	host   supervisor.HostChild
	// stopping marks a host child stopped on purpose (offline, restart, reset): no crash wait.
	stopping map[supervisor.HostChild]bool
	held     int // >0: an admin operation holds the host child stopped
	// paused: the host child is down on purpose (rootupdate Deps.Paused). Set before an admin operation stops it,
	// cleared only when the next host child reports ready or ends by itself, so the gap never counts as a failure.
	paused  bool
	retired bool // uninstall: stop both children and never start them again
	// hostFailure is why the last host child did not start or ended by itself, until one reports ready:
	// Status gives it to an install waiting for readiness, so its error names the real cause.
	hostFailure string
	// stopGuard ends the in-process machine guard and waits for it (uninstall: machineguard.Purge needs it stopped).
	stopGuard  func()
	enrollment []byte
	wake       chan struct{}

	// opMu serializes admin operations that hold the host child and the updater's in-place restart, so a restart
	// never lands between set-user's chown and its record write, and two mutations never interleave.
	opMu sync.Mutex
	// serve answers the admin socket (adminapi.Serve; a test seam).
	serve func(context.Context, net.Listener, adminapi.Supervisor) error
	// removeRecipe removes the machine-wide recipe ENV and binding on reset (recipeenv.Remove; a test seam).
	removeRecipe func(context.Context) error
	// trust re-runs the in-process guard's browser trust (machineguard.Trust; a test seam).
	trust func(context.Context) error
	// runGuard, failClosed and notifyReady are machineguard.RunInProcess, FailClosed and NotifyReady (test seams).
	runGuard    func(context.Context, machineguard.Config) error
	failClosed  func(context.Context) error
	notifyReady func() error
	// refreshManuals installs the running release's manual pages at a root start (installManuals; a test seam).
	refreshManuals func() error
	// ensureTray places the menu bar app this pb carries at a root start (hostinstall.EnsureTray; a test seam).
	ensureTray func(context.Context, statedir.Install) error
	// recipeBind is recipeenv.Bind (a test seam).
	recipeBind func(ctx context.Context, token, name string) error
	// newWatchdog is systemd's watchdog settings for this process (test seam).
	newWatchdog func() (watchdogNotifier, error)
	// serviceDisabled reports the owner's disable of paperboatd's own service (hostinstall.ServiceDisabled; a test seam).
	serviceDisabled func(context.Context) bool
	// started is the platform's start step that must wait for the machine guard (platformHooks.started: the
	// container's sshd and enrollment credential); nil without hooks.
	started func(context.Context)
	// enrollmentConfirmed is platformHooks.enrollmentConfirmed (Windows removes root\enrollment.json); nil without hooks.
	enrollmentConfirmed func()
	// applySupplied installs an administrator's release file (rootupdate.ApplySupplied; a test seam).
	applySupplied func(ctx context.Context, path string, force bool) (json.RawMessage, error)
	// sshKeys serializes OpSSHAuthorizedKeys and owns the server JWKS it verifies CA sets with (paperboatd_sshkeys.go).
	sshKeys      sshKeysState
	writeInstall func(statedir.Install) error // statedir.WriteInstall; a variable for tests
	// automaticDefault is the automatic-update setting while root/update/settings.json does not exist: the running
	// build's (installsource.AutomaticUpdates). A saved settings.json always wins.
	automaticDefault bool

	// keepAwake is the last policy applied (paperboatd_keepawake.go); keepAwakeMu serializes applying it.
	keepAwakeMu sync.Mutex
	// scanning is held by the one LAN scan that runs at a time (paperboatd_lanscan.go).
	scanning  sync.Mutex
	keepAwake keepAwakeRecord

	// gate is the host child's update gate (rootupdate.HostGate): repair drains file transfers before its restart.
	gate rootupdate.GateFunc

	// stopRun ends run (a rollback whose restart returned); exitCode is RunPaperboatd's status then.
	stopRun  func()
	exitCode atomic.Int32
}

func newPaperboatd(platform supervisor.Platform, record statedir.Install, stdout, stderr io.Writer) *paperboatd {
	return &paperboatd{
		platform: platform, record: record, stdout: stdout, stderr: stderr,
		backoffMin: time.Second, backoffMax: 30 * time.Second, readyWarnAfter: time.Minute, now: time.Now,
		stopping: map[supervisor.HostChild]bool{}, wake: make(chan struct{}, 1), serve: adminapi.Serve,
		removeRecipe: recipeenv.Remove, trust: machineguard.Trust, applySupplied: rootupdate.ApplySupplied,
		writeInstall: statedir.WriteInstall, runGuard: machineguard.RunInProcess, failClosed: machineguard.FailClosed,
		notifyReady: machineguard.NotifyReady, newWatchdog: newWatchdogNotifier, refreshManuals: installManuals, ensureTray: hostinstall.EnsureTray, recipeBind: recipeenv.Bind, serviceDisabled: hostinstall.ServiceDisabled,
		automaticDefault: installsource.AutomaticUpdates(buildinfo.Distribution), gate: rootupdate.HostGate(record.SID),
	}
}

func (d *paperboatd) current() statedir.Install {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.record
}

// offline reports root/offline present: the login user chose to go offline (pb daemon stop).
func offline() bool {
	_, err := os.Lstat(statedir.OfflineFile())
	return err == nil
}

func (d *paperboatd) nudge() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// mayStartLocked: not retired, no admin operation holds the host child, and the login user did not go offline.
func (d *paperboatd) mayStartLocked() bool { return !d.retired && d.held == 0 && !offline() }

// superviseHost runs the host child until ctx ends: started again after a crash with a doubling wait (backoffMin up
// to backoffMax, reset once a child ran hostStableAfter), not started while offline, held or retired, stopped
// (pipe closed, then terminated after hostStopLimit) when ctx ends.
// sessionsGapMax caps the gap between sessions starts a host child asks for.
const sessionsGapMax = 5 * time.Minute

// nextSessionsGap is the gap after a requested sessions start, given the time since the previous one: a start within
// twice the gap doubles it (to sessionsGapMax), a quiet spell resets it to a second.
func nextSessionsGap(gap, since time.Duration) time.Duration {
	if since < 2*gap {
		return min(2*gap, sessionsGapMax)
	}
	return time.Second
}

func (d *paperboatd) superviseHost(ctx context.Context) {
	backoff := d.backoffMin
	var sessionsStarted time.Time
	sessionsGap := time.Second
	for ctx.Err() == nil {
		d.mu.Lock()
		if !d.mayStartLocked() {
			d.mu.Unlock()
			select {
			case <-ctx.Done():
				return
			case <-d.wake:
			case <-time.After(5 * time.Second): // root/offline removed by hand
			}
			continue
		}
		started := d.now()
		// d.mu is held since the top of the loop (d.current() would deadlock); SetUser writes d.record under it.
		host, err := d.platform.StartHost(ctx, d.record, d.enrollment)
		if err == nil {
			d.host = host
		} else {
			d.hostFailure = boundedHostFailure("starting the host child failed: " + err.Error())
		}
		d.mu.Unlock()
		if err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: starting the host child failed:", err)
		} else {
			// The enrollment credential is offered until a host child reports ready, then never again: a child that
			// was offered one reports ready only once enrolled, so a failed enrollment is offered again.
			ready := host.Ready()
			warn := time.NewTimer(d.readyWarnAfter)
			// The host child's sessions requests start at most one sessions process per sessionsGap: a request within
			// the gap runs when it is over (sessionsDue), so a quick second request is not lost, and the gap doubles
			// while requests keep coming (nextSessionsGap), so a host child that keeps asking cannot make paperboatd
			// start processes (and, in the Windows S4U case, load profiles) without end.
			var sessionsDue <-chan time.Time
			startSessions := func() {
				now := d.now()
				sessionsGap = nextSessionsGap(sessionsGap, now.Sub(sessionsStarted))
				sessionsStarted, sessionsDue = now, nil
				err := d.platform.StartSessions(ctx, d.current())
				if err != nil {
					err = fmt.Errorf("starting the sessions process failed: %w", err)
					fmt.Fprintln(d.stderr, "paperboatd: the sessions start the host child asked for:", err)
				}
				if answerErr := host.AnswerSessions(err); answerErr != nil {
					fmt.Fprintln(d.stderr, "paperboatd: answering the host child's sessions request failed:", answerErr)
				}
			}
			for waiting := true; waiting; {
				select {
				case <-ready:
					d.mu.Lock()
					if _, pins := d.platform.(supervisor.SSHKeys); pins && d.enrollment != nil {
						go d.enrolled(ctx, d.enrollment)
					} else if d.enrollment != nil && d.enrollmentConfirmed != nil {
						d.enrollmentConfirmed()
					}
					d.enrollment = nil
					d.hostFailure = ""
					if !d.stopping[host] {
						d.paused = false // only a child nobody is stopping ends the deliberate gap
					}
					d.mu.Unlock()
					ready = nil
					warn.Stop()
				case <-host.Sessions():
					if wait := sessionsGap - d.now().Sub(sessionsStarted); wait <= 0 {
						startSessions()
					} else if sessionsDue == nil {
						sessionsDue = time.After(wait)
					}
				case <-sessionsDue:
					startSessions()
				case <-warn.C:
					fmt.Fprintf(d.stderr, "paperboatd: the host child is running but has not reported ready after %s\n", d.readyWarnAfter)
				case <-host.Done():
					waiting = false
				case <-ctx.Done():
					warn.Stop()
					if restartingForInstall(d.now()) {
						// The pipe closes when this process exits: the host child's hostd serves until the next
						// paperboatd's host child takes its listeners over.
						if err := host.Retire(); err != nil {
							fmt.Fprintln(d.stderr, "paperboatd: telling the host child to hand over failed:", err)
						}
						return
					}
					if err := d.stopHost(context.WithoutCancel(ctx)); err != nil {
						fmt.Fprintln(d.stderr, "paperboatd: stopping the host child:", err)
					}
					return
				}
			}
			warn.Stop()
			d.mu.Lock()
			if d.host == host {
				d.host = nil
			}
			requested := d.stopping[host]
			delete(d.stopping, host)
			if !requested {
				d.paused = false // it ended by itself: a crash, which the update confirmation must see
				d.hostFailure = hostExit(d.now().Sub(started), host.ExitCode())
			}
			d.mu.Unlock()
			if requested {
				backoff = d.backoffMin
				continue // an admin operation stopped it: no crash wait
			}
			if d.enrollmentRefused(host.ExitCode()) {
				return
			}
			fmt.Fprintf(d.stderr, "paperboatd: the host child ended (exit %d); starting it again in %s\n", host.ExitCode(), backoff)
		}
		if d.now().Sub(started) >= hostStableAfter {
			backoff = d.backoffMin
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, d.backoffMax)
	}
}

// enrollmentRefused handles a host child ended because the server finally refused the offered
// enrollment credential: it is never offered again. A container's foreground paperboatd then fails
// instead of restarting with the same spent token. It reports whether supervision stops.
func (d *paperboatd) enrollmentRefused(code int) bool {
	if code != EnrollmentRefusedExitCode {
		return false
	}
	d.mu.Lock()
	offered := d.enrollment != nil
	d.enrollment = nil
	d.mu.Unlock()
	if !offered {
		return false
	}
	if !d.container {
		// Windows keeps the installer's credential (root\enrollment.json) to offer again until a child is ready: drop
		// it too, or every service start offers the spent token once more.
		if d.enrollmentConfirmed != nil {
			d.enrollmentConfirmed()
		}
		fmt.Fprintln(d.stderr, "paperboatd: the server refused the enrollment credential; it is not offered again")
		return false
	}
	fmt.Fprintln(d.stderr, "paperboatd: the server refused PAPERBOAT_ENROLLMENT_CREDENTIAL; start the container again with a new token from pb machine add")
	d.exitCode.Store(paperboatdExitConfig)
	if d.stopRun != nil {
		d.stopRun()
	}
	return true
}

// restartingForInstall reports the installer's fresh root/restarting marker (only root writes root/): this stop is
// the installer restarting the unit over a running install (pb install), not a shutdown, uninstall or service stop.
func restartingForInstall(now time.Time) bool {
	info, err := os.Lstat(statedir.RestartingFile())
	return err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) < installRestartWindow
}

// stopHost stops the running host child, if any, and waits for it.
func (d *paperboatd) stopHost(ctx context.Context) error {
	d.mu.Lock()
	host := d.host
	if host != nil {
		d.stopping[host] = true
	}
	d.mu.Unlock()
	if host == nil {
		return nil
	}
	stopCtx, cancel := context.WithTimeout(ctx, hostStopLimit+10*time.Second)
	defer cancel()
	err := host.Stop(stopCtx)
	select {
	case <-host.Done():
	case <-stopCtx.Done():
		err = errors.Join(err, errors.New("the host child did not stop in time"))
	}
	return err
}

func (d *paperboatd) hold(ctx context.Context, fn func() error) error {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	d.mu.Lock()
	d.held++
	// Paused and "being stopped" together, under one lock: a ready line the old child sends now must not end it.
	d.paused = true
	if d.host != nil {
		d.stopping[d.host] = true
	}
	d.mu.Unlock()
	// fn (chown, wipe, record) never runs while the old host child or its processes still hold files in user/.
	err := d.stopHost(ctx)
	if err == nil {
		err = fn()
	} else {
		err = fmt.Errorf("stopping the host child failed: %w", err)
	}
	d.mu.Lock()
	d.held--
	d.mu.Unlock()
	d.nudge()
	return err
}

// hostExit says how the host child ended by itself; a rolled-back update names it.
func hostExit(ran time.Duration, code int) string {
	how := "ended at once"
	if ran >= 3*time.Second {
		how = "exited after " + ran.Round(time.Second).String()
	}
	return fmt.Sprintf("the host child %s (exit status %d)", how, code)
}

func (d *paperboatd) lastHostFailure() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hostFailure
}

// hostReady reports the running host child's "ready" line (it serves: daemoncmd hostChildReady).
func (d *paperboatd) hostReady(ctx context.Context) bool {
	d.mu.Lock()
	host := d.host
	d.mu.Unlock()
	if host == nil {
		return false
	}
	select {
	case <-host.Ready():
		return true
	default:
		return false
	}
}

// updateReady is the updater's ready check: the host child's "ready" line, or offline by choice.
func (d *paperboatd) updateReady(ctx context.Context) bool { return offline() || d.hostReady(ctx) }

// --- adminapi.Supervisor ---

func (d *paperboatd) LoginUser() string { return d.current().LoginUser }

func (d *paperboatd) Status(ctx context.Context) adminapi.Status {
	d.mu.Lock()
	running := d.host != nil
	loginUser, controlURL := d.record.LoginUser, d.record.ControlURL
	hostFailure := d.hostFailure
	d.mu.Unlock()
	_, bindingErr := os.Lstat(statedir.RecipeBindingFile())
	// The host child says whether the sessions child serves: paperboatd never probes it.
	identity, identityErr := d.hostIdentity(ctx)
	return adminapi.Status{
		Version: buildinfo.Version, LoginUser: loginUser, Online: !offline(), HostRunning: running,
		HostReady: d.hostReady(ctx), Root: d.platform.Root(), RecipeBound: bindingErr == nil,
		Sessions: identityErr == nil && identity.Sessions, HostFailure: hostFailure, ControlURL: controlURL,
	}
}

// boundedHostFailure keeps a start error to what an install error can carry.
func boundedHostFailure(text string) string {
	if len(text) > 400 {
		return text[:400] + "..."
	}
	return text
}

// SetOnline is pb daemon start/stop: remove or write root/offline, then start or stop the host child.
func (d *paperboatd) SetOnline(ctx context.Context, online bool) error {
	if online {
		if err := os.Remove(statedir.OfflineFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		d.nudge()
		return nil
	}
	return d.hold(ctx, func() error {
		if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
			return err
		}
		return writeRootFile(statedir.OfflineFile(), nil)
	})
}

func (d *paperboatd) RestartHost(ctx context.Context) error {
	return d.hold(ctx, func() error { return nil })
}

// Reset stops both children, has the login user empty user/ and re-create its tree (paperboatd never
// deletes by path inside user/), then starts them again. root/ and the install record stay. A failure
// before the wipe starts is adminapi.ErrStateKept: the caller may say nothing was lost.
func (d *paperboatd) Reset(ctx context.Context) error {
	wiping := false
	err := d.hold(ctx, func() error {
		record := d.current()
		if err := d.platform.StopSessions(ctx, record); err != nil {
			// Wiping under a live sessions process would remove the files that name it.
			return fmt.Errorf("ending the open terminals failed, so nothing was reset; restart this computer, then run pb reset again: %w", err)
		}
		if d.platform.Root() {
			if err := d.removeRecipe(ctx); err != nil {
				return fmt.Errorf("removing the recipe ENV failed: %w", err)
			}
		}
		if err := d.platform.PrepareDirs(record); err != nil {
			return err
		}
		wiping = true
		if _, err := d.platform.RunUserDir(ctx, record, "wipe", nil); err != nil {
			return fmt.Errorf("clearing this computer's Paperboat state failed: %w", err)
		}
		if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
			return err
		}
		return d.platform.StartSessions(ctx, record)
	})
	if err != nil && !wiping {
		return fmt.Errorf("%w; %w", err, adminapi.ErrStateKept)
	}
	return err
}

// Repair re-creates the directories (root side by fd, user side as the login user), restarts the host child and then
// repairs the managed sshd (Windows), outside the hold so the host child is not kept down while it runs. The running
// version is asked first, the same as before an update. A send this cuts resumes at the next host child from what arrived.
func (d *paperboatd) Repair(ctx context.Context) error {
	abort, err := rootupdate.DrainForRestart(ctx, d.gate, func(note string) { slog.Info(note) })
	if err != nil {
		return fmt.Errorf("restarting the Paperboat host process: %w", err)
	}
	err = d.hold(ctx, func() error {
		record := d.current()
		if err := d.platform.PrepareDirs(record); err != nil {
			return err
		}
		if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
			return err
		}
		return d.platform.StartSessions(ctx, record)
	})
	if err != nil {
		abort()
		return err
	}
	return d.platform.RepairManagedSSH(ctx, d.current())
}

// updateAnswer makes a pb this service cannot replace a refusal the CLI prints as it is.
func updateAnswer(result json.RawMessage, err error) (json.RawMessage, error) {
	switch {
	case errors.Is(err, rootupdate.ErrUnsupported):
		return nil, paperboatdRefusal(err.Error())
	case errors.Is(err, rootupdate.ErrInProgress), errors.Is(err, installlock.ErrBusy):
		return nil, &adminapi.Error{Code: adminapi.CodeUpdateBusy, Message: err.Error()}
	case diskspace.IsFull(err) && !errors.Is(err, rootupdate.ErrRestoreFailed):
		return nil, &adminapi.Error{Code: adminapi.CodeDiskFull, Message: "there is not enough free disk space to install the update, so nothing was changed; free some space and run pb update again"}
	}
	return result, err
}

// ownsInstall reports whether this paperboatd updates pb and applies a recipe's ENV: as root, and in a container run with
// --user, whose user owns the pb the installer put in ~/.local/bin (rootupdate.ErrUnsupported when it belongs to the
// image) and gets the ENV in their own startup files.
func (d *paperboatd) ownsInstall() bool { return d.platform.Root() || d.container }

func (d *paperboatd) UpdateNow(ctx context.Context) (json.RawMessage, error) {
	if !d.ownsInstall() {
		return nil, errUnavailableUserMode
	}
	return updateAnswer(rootupdate.Now(ctx))
}

// ToServerVersion is OpToServerVersion: up or, once agreed, down to the version this computer's server names.
func (d *paperboatd) ToServerVersion(ctx context.Context, args adminapi.ToServerVersionArgs) (json.RawMessage, error) {
	if !d.ownsInstall() {
		return nil, errUnavailableUserMode
	}
	return updateAnswer(rootupdate.ToServer(ctx, args.Agreed))
}

// JoinVersion is OpJoinVersion (administrator): the version of the server a computer that belongs nowhere joins next.
func (d *paperboatd) JoinVersion(ctx context.Context, args adminapi.JoinVersionArgs) (json.RawMessage, error) {
	if !d.ownsInstall() {
		return nil, errUnavailableUserMode
	}
	return updateAnswer(rootupdate.Join(ctx, args.Version))
}

func (d *paperboatd) UpdateState(ctx context.Context) (json.RawMessage, error) {
	if !d.ownsInstall() {
		return nil, errUnavailableUserMode
	}
	return rootupdate.State()
}

// Uninstall only stops both children and the machine guard and stops restarting them, then answers; the root CLI
// purges the guard's rules and trust and removes the unit, the binary and the state. In user mode
// (a container run with --user) the daemon's uid is admin.
func (d *paperboatd) Uninstall(ctx context.Context) error {
	d.mu.Lock()
	d.retired = true
	stopGuard := d.stopGuard
	d.mu.Unlock()
	err := d.stopHost(ctx)
	// Not the uninstall's answer: the removal that follows ends every process of this install, with more rights.
	if stopErr := d.platform.StopSessions(ctx, d.current()); stopErr != nil {
		fmt.Fprintln(d.stderr, "paperboatd: ending the terminals failed, left to the removal:", stopErr)
	}
	err = errors.Join(err, d.forgetOwner(ctx))
	if d.ownsInstall() {
		err = errors.Join(err, d.removeRecipe(ctx)) // no recipe ENV outlives the install
	}
	if stopGuard != nil {
		stopGuard() // after the children that use it; machineguard.Purge refuses while it serves
	}
	return err
}

// SetUser changes the login user: stop both children, record the new account, move the old account's user/ out of
// reach (Platform.ParkUserDir) and give the new account a fresh one, start again. Terminals of the old account end
// and this computer is signed out: the new account signs in or pairs again.
func (d *paperboatd) SetUser(ctx context.Context, args adminapi.SetUserArgs) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	name := strings.TrimSpace(args.User)
	// A Windows account is DOMAIN\user: the admin layer allows one backslash, and the account database decides what exists.
	if name == "" || len(name) > 256 || strings.ContainsAny(name, "/\x00\n") {
		return paperboatdRefusal("name an account on this computer")
	}
	next, err := accountRecord(name, d.current())
	if err != nil {
		return err
	}
	if sameLoginUser(next, d.current()) {
		// It would park this account's own state and sign the computer out for nothing.
		return paperboatdRefusal(name + " is already this computer's login user")
	}
	var stopped error
	var old string
	err = d.hold(ctx, func() error {
		previous := d.current()
		// A failure does not block the change; it is reported after it.
		old, stopped = previous.LoginUser, d.platform.StopSessions(ctx, previous)
		// The trusted account goes first: a crash after it leaves the new user with none, never the old user's.
		if err := d.forgetOwner(ctx); err != nil {
			return err
		}
		// Move the old trees first, then record the new account: a crash in between leaves the old record and no
		// user/ (the next start makes a fresh one), never the new record over the old account's tree.
		changed := d.platform.ParkUserDir()
		if changed == nil {
			if changed = d.writeInstall(next); changed == nil {
				d.mu.Lock()
				d.record = next
				d.mu.Unlock()
			} else {
				// The record still names the old account: its trees go back, so a retry never parks over them.
				changed = errors.Join(changed, d.platform.RestoreUserDir())
			}
		}
		if changed != nil {
			changed = fmt.Errorf("changing the login user from %s to %s failed: %w", previous.LoginUser, next.LoginUser, changed)
		}
		// Whichever account is recorded now gets its directories and sessions back.
		record := d.current()
		if err := d.platform.PrepareDirs(record); err != nil {
			return errors.Join(changed, err)
		}
		if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
			return errors.Join(changed, err)
		}
		return errors.Join(changed, d.platform.StartSessions(ctx, record))
	})
	switch {
	case stopped == nil:
		return err
	case err == nil:
		return fmt.Errorf("the login user was changed to %s, but %s's terminals may still run; restart this computer to end them: %w", next.LoginUser, old, stopped)
	}
	return errors.Join(err, fmt.Errorf("ending %s's open terminals failed: %w", old, stopped))
}

// sameLoginUser: Windows records have UID -1 on both sides, so they are the same account only by SID; Unix by UID.
func sameLoginUser(next, current statedir.Install) bool {
	if next.SID != "" {
		return next.SID == current.SID
	}
	return next.UID == current.UID
}

// RecipeBind pairs this machine from a recipe; on Windows the answer names the account managed SSH now trusts (the
// recipe session's, pinned by recipeOwner), read back from the root\ pin.
func (d *paperboatd) RecipeBind(ctx context.Context, args adminapi.RecipeBindArgs) (adminapi.RecipeBound, error) {
	if !d.ownsInstall() {
		return adminapi.RecipeBound{}, errUnavailableUserMode
	}
	if len(args.Token) == 0 || len(args.Token) > 4<<10 {
		return adminapi.RecipeBound{}, paperboatdRefusal("the recipe token is missing or too long")
	}
	if err := d.bindRecipe(ctx, args.Token, args.Name); err != nil {
		return adminapi.RecipeBound{}, err
	}
	if _, ok := d.platform.(supervisor.SSHKeys); !ok {
		return adminapi.RecipeBound{}, nil
	}
	pin, err := readCASetPin()
	return adminapi.RecipeBound{OwnerAccountID: pin.OwnerAccountID}, err
}

// bindRecipe is recipeenv.Bind, waiting a few seconds for the recipe service of a paperboatd that has just started
// (a container's first `pb pair` starts it and binds at once).
func (d *paperboatd) bindRecipe(ctx context.Context, token, name string) error {
	// The limit is for the wait alone: a pairing it cut off left the machine half added.
	deadline := time.After(recipeStartWait)
	ticker := time.NewTicker(recipeStartPoll)
	defer ticker.Stop()
	for {
		err := d.recipeBind(ctx, token, name)
		if !errors.Is(err, recipeenv.ErrNotRunning) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-deadline:
			return err
		case <-ticker.C:
		}
	}
}

// recipeStartWait and recipeStartPoll bound that wait; variables for tests.
var (
	recipeStartWait = 15 * time.Second
	recipeStartPoll = 100 * time.Millisecond
)

// writeRootFile replaces path in root/ (root-only, so no other account can plant a link there).
func writeRootFile(path string, data []byte) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

// Trust is OpTrust (`pb trust`): the in-process machine guard prepares its local CA again and may ask at the
// screen (macOS keychain prompt). A trust still waiting for that answer is adminapi.ErrTrustPending.
func (d *paperboatd) Trust(ctx context.Context) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	err := d.trust(ctx)
	if errors.Is(err, machineguard.ErrTrustPending) {
		return fmt.Errorf("%w: %w", adminapi.ErrTrustPending, err)
	}
	return err
}

// UpdateFrom is OpUpdateFrom (administrator): rootupdate opens the named release file without following links and
// verifies it exactly as a downloaded release before installing it.
func (d *paperboatd) UpdateFrom(ctx context.Context, args adminapi.UpdateFromArgs) (json.RawMessage, error) {
	if !d.ownsInstall() {
		return nil, errUnavailableUserMode
	}
	if !filepath.IsAbs(args.Path) || filepath.Clean(args.Path) != args.Path || len(args.Path) > 4096 {
		return nil, paperboatdRefusal("name the release file by its absolute path")
	}
	return updateAnswer(d.applySupplied(ctx, args.Path, args.Force))
}

// UpdateSettings is OpUpdateSettings: automatic updates on or off and the maintenance time, in root/update.
func (d *paperboatd) UpdateSettings(ctx context.Context, args adminapi.UpdateSettingsArgs) error {
	if !d.ownsInstall() {
		return errUnavailableUserMode
	}
	return rootupdate.UpdateSettings(d.automaticDefault, func(settings *autoupdate.Preferences) error {
		if args.Enabled != nil {
			settings.Enabled = *args.Enabled
		}
		if args.LocalTime != "" {
			settings.LocalTime = args.LocalTime
		}
		if err := settings.Validate(); err != nil {
			return paperboatdRefusal(err.Error())
		}
		return nil
	})
}

var _ adminapi.Supervisor = (*paperboatd)(nil)

// reportPaperboatdFailure prints and reports a failed start. A refusal, a stop or a full or read-only disk (and
// whatever else the failing step names as expected) is observed; anything else, or anything joined beside those,
// is sent with a support reference.
func reportPaperboatdFailure(ctx context.Context, stderr io.Writer, err error, expected ...error) {
	message := "paperboatd: " + err.Error()
	expected = append(expected, errPaperboatdRefused, context.Canceled, context.DeadlineExceeded, syscall.EROFS, syscall.ENOSPC, syscall.EDQUOT)
	if ctx.Err() != nil || runtimeCausesOnly(err, expected...) {
		fmt.Fprintln(stderr, message)
		observeRuntimeFailure(ctx, "daemon", err)
		return
	}
	fault := errorreport.Current().CaptureFailure(ctx, "paperboat-daemon", "daemon", "command", "unexpected_cli_failure", err)
	fmt.Fprintln(stderr, message+"\npaperboatd: Support reference: "+fault.SupportReference+". Run `pb bugreport` to send the details.")
}

// platformHooks are the start steps only some platforms need (Unix: root-side directory checks before anything in
// root/ is read, the install record created without a service manager, the container's sshd and enrollment
// credential; Windows: the installer's enrollment).
type platformHooks interface {
	prepareRootSide() error
	readInstall() (statedir.Install, error)
	checkStart(record statedir.Install) error // a start that cannot work, refused before any child (and before anything else)
	containerMode() bool                      // the machine guard runs in container mode
	// discardFirstStart removes what a container's first start created (install record, user directories) when it is
	// refused before any child ran: nothing else is in them, and a leftover record names this account as the
	// computer's login user and locks every other account out.
	discardFirstStart()
	// started runs once the machine guard's rules are loaded (paperboatd.startInOrder): the container's sshd, and the
	// enrollment credential the first host child gets.
	started(ctx context.Context, record statedir.Install) (enrollment []byte)
	// enrollmentConfirmed runs when a host child that was offered the enrollment reports ready, which it does only
	// once enrolled (daemoncmd host child): the platform drops what it kept to offer the enrollment again.
	enrollmentConfirmed()
	output() (stdout, stderr io.Writer)
}

// recoverInterruptedInstall is hostinstall.RecoverInterrupted; tests replace it.
var recoverInterruptedInstall = hostinstall.RecoverInterrupted

// RunPaperboatd is paperboatd on every system (the Windows service calls it): verify root's directories,
// read the install record, prepare the directories, check a pending update, then serve the admin socket and run
// both children until ctx ends. The return value is the process exit status. It never exits over an update
// problem: that would only loop under the service manager's restart.
func RunPaperboatd(ctx context.Context, platform supervisor.Platform) int {
	// First, before any command runs: the guard's sockets the previous paperboatd left in systemd's store.
	machineguard.AdoptInherited()
	stdout, stderr := io.Writer(os.Stdout), io.Writer(os.Stderr)
	hooks, _ := platform.(platformHooks)
	if hooks != nil {
		stdout, stderr = hooks.output()
	}
	fail := func(err error, expected ...error) int {
		reportPaperboatdFailure(ctx, stderr, err, expected...)
		if ctx.Err() != nil {
			return 0
		}
		return paperboatdExitConfig
	}
	readInstall := statedir.ReadInstall
	if hooks != nil {
		if err := hooks.prepareRootSide(); err != nil {
			return fail(fmt.Errorf("preparing %s failed: %w", statedir.Base(), err), os.ErrPermission) // state this user may not write
		}
		readInstall = hooks.readInstall
		// A killed pb install is undone before its record is read, and the restored binary starts in this one's
		// place (the service manager starts it, or the exec does). A failure is logged and this version serves.
		restored, err := recoverInterruptedInstall(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "paperboatd: undoing an interrupted install did not finish:", err)
		}
		if restored { // whatever came back runs now; this process is the killed install's version
			fmt.Fprintln(stderr, "paperboatd: an interrupted install was undone; restarting on the previous version")
			if err := platform.Restart(ctx); err != nil {
				fmt.Fprintln(stderr, "paperboatd: restarting on the previous version failed:", err)
			}
			return 1
		}
	}
	_, probe := statedir.ReadInstall()
	firstStart := hooks != nil && hooks.containerMode() && errors.Is(probe, statedir.ErrNotInstalled)
	record, err := readInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return fail(paperboatdRefusal("Paperboat is not installed on this computer: run the installer"))
	}
	if err != nil {
		return fail(err)
	}
	childrenStarted := false
	defer func() {
		if firstStart && !childrenStarted {
			hooks.discardFirstStart()
		}
	}()
	prepare := func() int {
		if err := platform.PrepareDirs(record); err != nil {
			return fail(fmt.Errorf("preparing %s failed: %w", statedir.Base(), err), os.ErrPermission) // state this user may not write
		}
		return 0
	}
	// Without hooks PrepareDirs also makes root's side, which the update check needs; with them (Unix) root's side
	// is already verified, so nothing touches user/ (a login user's FUSE mount could hang root) before EarlyStart.
	if hooks == nil {
		if code := prepare(); code != 0 {
			return code
		}
	}
	root := platform.Root()
	if root || hooks != nil && hooks.containerMode() {
		// A pending update that already failed to start once is rolled back (and paperboatd restarted) here. Only a
		// rollback whose restart returned ends this process (the service manager starts the restored binary);
		// anything else is logged and this version keeps serving: exiting would only loop under Restart=always.
		if err := rootupdate.EarlyStart(ctx, platform.Restart, guardFailClosed); errors.Is(err, rootupdate.ErrRolledBack) {
			fmt.Fprintln(stderr, "paperboatd:", err)
			return 1
		} else if err != nil {
			fmt.Fprintln(stderr, "paperboatd: checking the pending update failed; continuing with this version:", err)
		}
	}
	if root {
		// Awake by default until the host child hands over the machine's availability policy.
		if err := platform.KeepAwake(ctx, true); err != nil {
			fmt.Fprintln(stderr, "paperboatd: keeping the computer awake failed:", err)
		}
		defer func() { _ = platform.KeepAwake(context.Background(), false) }()
	}
	if hooks != nil {
		if code := prepare(); code != 0 {
			return code
		}
		// A start that cannot work is refused once, before any child exists (a container then exits 78 instead of the host
		// child restarting forever).
		if err := hooks.checkStart(record); err != nil {
			return fail(err)
		}
	}
	if hooks != nil && testing.Testing() {
		// The children are this executable: in a test binary they would run the whole test suite again, each
		// starting more (a fork bomb). Tests drive paperboatd through fake platforms instead.
		return fail(paperboatdRefusal("paperboatd does not start its children from a test binary"))
	}
	childrenStarted = true
	// Everything started from here on (the hooks' container sshd, the children) ends when RunPaperboatd returns.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	d := newPaperboatd(platform, record, stdout, stderr)
	if hooks != nil {
		d.container = hooks.containerMode()
		d.started = func(ctx context.Context) {
			enrollment := hooks.started(ctx, record)
			d.mu.Lock()
			d.enrollment = enrollment
			d.mu.Unlock()
		}
		d.enrollmentConfirmed = hooks.enrollmentConfirmed
	}
	admin, err := listenAdmin()
	if err != nil {
		// Never run without the control plane (offline, reset, stop); the service manager starts paperboatd again.
		fmt.Fprintln(stderr, "paperboatd: opening the admin socket failed; exiting so the service manager retries:", err)
		return paperboatdExitConfig
	}
	d.stopRun = stop
	d.run(runCtx, admin)
	return int(d.exitCode.Load())
}

// guardFailClosed loads the machine guard's block-only rules right before paperboatd replaces itself.
func guardFailClosed() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = machineguard.FailClosed(ctx)
}

// updateProbe is the ready host child's own report: the updater's pre-swap baseline and its post-swap comparison.
func (d *paperboatd) updateProbe(ctx context.Context) (rootupdate.Health, error) {
	if !d.hostReady(ctx) {
		return rootupdate.Health{}, errHostNotReady
	}
	client, err := workClient(d.current())
	if err != nil {
		return rootupdate.Health{}, err
	}
	snapshot, err := client.Snapshot(ctx)
	if err != nil {
		return rootupdate.Health{}, err
	}
	health := rootupdate.Health{State: snapshot.DaemonState, Version: snapshot.DaemonVersion, Machines: len(snapshot.Machines)}
	for _, item := range snapshot.Health {
		health.Codes = append(health.Codes, item.Code)
	}
	return health, nil
}

// errHostNotReady: no host child has said ready, so nothing answers on the work socket yet.
var errHostNotReady = errors.New("the host child is not ready")

// hostIdentity asks the ready host child's work socket for the enrolled machine and the sign-in state (paperboatd
// never reads user/ itself).
func (d *paperboatd) hostIdentity(ctx context.Context) (localapi.LocalIdentity, error) {
	if !d.hostReady(ctx) {
		return localapi.LocalIdentity{}, errHostNotReady
	}
	client, err := workClient(d.current())
	if err != nil {
		return localapi.LocalIdentity{}, err
	}
	return client.Identity(ctx)
}

// updateMachineID is rootupdate's MachineID: "" while signed out or unknown.
func (d *paperboatd) updateMachineID(ctx context.Context) (string, error) {
	identity, err := d.hostIdentity(ctx)
	if err != nil || !identity.SignedIn {
		return "", nil
	}
	return identity.MachineID, nil
}

// updateBelongs is rootupdate's Belongs: signed out still belongs, and a host child that does not answer is an error.
func (d *paperboatd) updateBelongs(ctx context.Context) (bool, error) {
	identity, err := d.hostIdentity(ctx)
	return identity.Registered, err
}

// askServerPolicy reads the public update policy of this computer's server (rootupdate AskServer): no sign-in goes with it,
// and a redirect to another server is not followed.
func askServerPolicy(ctx context.Context, server string) (api.UpdatePolicy, error) {
	return api.FetchUpdatePolicy(ctx, server, &http.Client{Transport: api.SharedTransport(), Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

// updateEligible is rootupdate's Eligible: the owner did not disable paperboatd's service, the host
// child is ready and the computer is signed in.
func (d *paperboatd) updateEligible(ctx context.Context) bool {
	if d.serviceDisabled(ctx) {
		return false
	}
	identity, err := d.hostIdentity(ctx)
	return err == nil && identity.SignedIn && identity.MachineID != ""
}

// runMachineGuard runs the in-process machine guard, started again with a doubling wait (1 s to 30 s) when it
// stops by itself.
func (d *paperboatd) runMachineGuard(ctx context.Context) error {
	wait := d.backoffMin
	for ctx.Err() == nil {
		started := d.now()
		err := d.runGuard(ctx, machineguard.Config{Container: d.container, LoginUser: d.LoginUser, TCPListeners: machineservices.GuardLister(), ControlURL: d.current().ControlURL})
		if ctx.Err() != nil {
			return nil
		}
		fmt.Fprintf(d.stderr, "paperboatd: the machine guard stopped (%v); starting it again in %s\n", err, wait)
		if d.now().Sub(started) >= hostStableAfter {
			wait = d.backoffMin
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		wait = min(wait*2, d.backoffMax)
	}
	return nil
}

// rolledBack ends paperboatd after a rollback whose restart returned: the service manager starts the restored
// binary. Any other update error is only logged.
// updatePaused is rootupdate's Paused: the host child is down on purpose (see paperboatd.paused).
func (d *paperboatd) updatePaused() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.paused
}

// machineProof is recipeenv's MachineProof: `pb daemon __userdir machine-proof` as the login user, digest on stdin.
func (d *paperboatd) machineProof(ctx context.Context, digest []byte) ([]byte, error) {
	return d.platform.RunUserDir(ctx, d.current(), "machine-proof", digest)
}

// restartSerialized is the updater's Restart: it waits for a running admin operation (opMu) to finish first.
func (d *paperboatd) restartSerialized(ctx context.Context) error {
	d.opMu.Lock()
	defer d.opMu.Unlock()
	// The host child hands over to the next paperboatd's once this one is gone, instead of stopping.
	d.mu.Lock()
	host := d.host
	d.mu.Unlock()
	if host != nil {
		if err := host.Retire(); err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: telling the host child to hand over failed:", err)
		}
	}
	return d.platform.Restart(ctx)
}

func (d *paperboatd) rolledBack(err error) error {
	if errors.Is(err, rootupdate.ErrRolledBack) {
		fmt.Fprintln(d.stderr, "paperboatd:", err)
		d.exitCode.Store(1)
		if d.stopRun != nil {
			d.stopRun()
		}
	}
	return err
}

// startInOrder starts what can expose or block this machine only once the machine guard protects it:
// the guard's fail-closed rules, then READY to systemd (no login starts before the rules), the guard,
// then the container's sshd and enrollment, the login user's state, the sessions child and host child.
// A non-root paperboatd loads no rules.
func (d *paperboatd) startInOrder(ctx context.Context, start func(string, func(context.Context) error)) (hostDone <-chan struct{}) {
	record := d.current()
	if d.platform.Root() {
		failCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		// A container without nft or CAP_NET_ADMIN has none; the guard says so once (machineguard applyRules).
		if err := d.failClosed(failCtx); err != nil && !d.container {
			fmt.Fprintln(d.stderr, "paperboatd: loading the machine guard's fail-closed rules failed:", err)
		}
		cancel()
		if err := d.notifyReady(); err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: telling systemd the service started failed:", err)
		}
		d.startWatchdog(start)
		// Best effort, after READY: a failure is logged and never blocks the service (an update ships new pages).
		start("manual pages", func(context.Context) error { return d.refreshManuals() })
	}
	if d.platform.Root() || d.container { // without root (a container run with --user) the guard checks each caller itself
		guardCtx, endGuard := context.WithCancel(ctx)
		guardDone := make(chan struct{})
		d.mu.Lock()
		d.stopGuard = func() { endGuard(); <-guardDone }
		d.mu.Unlock()
		start("machine guard", func(context.Context) error {
			defer close(guardDone)
			return d.runMachineGuard(guardCtx)
		})
	}
	d.restoreKeepAwake(ctx)
	if d.started != nil {
		d.started(ctx)
	}
	if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: preparing the login user's state failed:", err)
	}
	if err := d.platform.StartSessions(ctx, record); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: starting the sessions child failed:", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.acceptEnrollment(ctx)
		d.superviseHost(ctx)
	}()
	return done
}

// run is paperboatd after its record is read and its directories exist: the admin socket, the sessions child, the
// host child and the root goroutines, until ctx ends (or the admin socket stops serving: exit 78).
func (d *paperboatd) run(ctx context.Context, admin net.Listener) {
	// This paperboatd serves now: the installer's marker for the previous one's stop is spent.
	if err := os.Remove(statedir.RestartingFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintln(d.stderr, "paperboatd: removing the installer's restart marker failed:", err)
	}
	var background sync.WaitGroup
	start := func(name string, fn func(context.Context) error) {
		background.Add(1)
		go func() {
			defer background.Done()
			defer safego.Report()
			if err := fn(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintf(d.stderr, "paperboatd: %s stopped: %v\n", name, err)
			}
		}()
	}
	start("admin socket", func(ctx context.Context) error {
		err := d.serve(ctx, admin, d)
		if ctx.Err() == nil {
			// Never run headless: without the admin socket nobody can take the machine offline, reset or stop it.
			fmt.Fprintln(d.stderr, "paperboatd: the admin socket stopped serving; exiting so the service manager restarts it:", err)
			d.exitCode.Store(paperboatdExitConfig)
			if d.stopRun != nil {
				d.stopRun()
			}
		}
		return err
	})
	record := d.current()
	hostDone := d.startInOrder(ctx, start)
	if d.ownsInstall() {
		start("updater", func(ctx context.Context) error {
			return d.rolledBack(rootupdate.Run(ctx, rootupdate.Deps{
				Restart:          d.restartSerialized,
				BeforeRestart:    guardFailClosed,
				RestartBlocked:   hostinstall.UpdateRestartBlocked,
				MachineID:        d.updateMachineID,
				Belongs:          d.updateBelongs,
				Server:           func() string { return strings.TrimRight(d.current().ControlURL, "/") },
				AskServer:        askServerPolicy,
				Eligible:         d.updateEligible,
				LoginUserSID:     record.SID,
				Paused:           d.updatePaused,
				HostFailure:      d.lastHostFailure,
				Probe:            d.updateProbe,
				AutomaticDefault: d.automaticDefault,
			}))
		})
		// After the admin socket serves and the host child was started; ready is the host child's "ready" line. A
		// failed confirmation is logged by start and paperboatd keeps serving, except after a rollback.
		start("update confirmation", func(ctx context.Context) error {
			return d.rolledBack(rootupdate.ConfirmOrRollback(ctx, d.updateReady))
		})
	}
	if d.platform.Root() {
		// The menu bar app this pb carries, placed (or replaced after an update or rollback) on every start.
		start("menu bar app", func(ctx context.Context) error { return d.ensureTray(ctx, record) })
	}
	if d.ownsInstall() {
		start("recipe ENV", func(ctx context.Context) error {
			return recipeenv.Run(ctx, recipeenv.Deps{
				ControlURL: record.ControlURL,
				// The host child completes the pairing as the login user (one JSON: recipeenv's).
				Enroll: func(ctx context.Context, request recipeenv.EnrollRequest) (recipeenv.Enrollment, error) {
					client, err := workClient(d.current())
					if err != nil {
						return recipeenv.Enrollment{}, err
					}
					return client.RecipeEnroll(ctx, request)
				},
				MachineProof: d.machineProof,
				BindOwner:    d.recipeOwner,
			})
		})
	}
	<-hostDone
	background.Wait()
}
