package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/recipeenv"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// paperboatd is the one service's OS-neutral logic (CONTRACT P2, AMENDMENT 1 D16): the admin operations
// (adminapi.Supervisor), the host child's state machine (start, restart with backoff, offline, held by an admin
// operation), and the order of reset and set-user. Everything that touches the operating system or the login
// user's files goes through supervisor.Platform: paperboatd_unix.go on Linux and macOS, P6's on Windows.

const (
	// hostStopLimit bounds a host child's drain before it is killed.
	hostStopLimit = 60 * time.Second
	// hostStableAfter: a host child that ran this long before ending starts again after the shortest wait.
	hostStableAfter = time.Minute
	// SupervisedEnv tells a child it was started by paperboatd (it must not start a supervisor of its own).
	SupervisedEnv = "PAPERBOAT_SUPERVISED"
	// LoginUserEnv and ControlURLEnv are set from the install record for every child.
	LoginUserEnv  = "PAPERBOAT_LOGIN_USER"
	ControlURLEnv = "PAPERBOAT_CONTROL_URL"
)

// HostEnrollment is what paperboatd writes to the host child's stdin on its first start when the deployment
// supplied a one-shot enrollment credential (a container): JSON, then stdin closes (AMENDMENT 1 A4). P3 reads it.
type HostEnrollment struct {
	Credential string `json:"enrollment_credential"`
	MachineID  string `json:"machine_id,omitempty"` // PAPERBOAT_MACHINE_ID: refuse a state enrolled as another machine
}

// errUnavailableUserMode answers root-only operations when paperboatd is not root.
var errUnavailableUserMode = errors.New("unavailable: the service does not run as root")

type paperboatdRefusal string

func (e paperboatdRefusal) Error() string { return string(e) }

type paperboatd struct {
	platform       supervisor.Platform
	container      bool
	stdout, stderr io.Writer

	backoffMin, backoffMax time.Duration
	now                    func() time.Time

	mu     sync.Mutex
	record statedir.Install
	host   supervisor.HostChild
	// stopping marks a host child stopped on purpose (offline, restart, reset): no crash wait.
	stopping   map[supervisor.HostChild]bool
	held       int  // >0: an admin operation holds the host child stopped
	retired    bool // uninstall: stop both children and never start them again
	enrollment []byte
	wake       chan struct{}
}

func newPaperboatd(platform supervisor.Platform, record statedir.Install, stdout, stderr io.Writer) *paperboatd {
	return &paperboatd{
		platform: platform, record: record, stdout: stdout, stderr: stderr,
		backoffMin: time.Second, backoffMax: 30 * time.Second, now: time.Now,
		stopping: map[supervisor.HostChild]bool{}, wake: make(chan struct{}, 1),
	}
}

func (d *paperboatd) current() statedir.Install {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.record
}

// offline reports root/offline present: the login user chose to go offline (pb service stop).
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
func (d *paperboatd) superviseHost(ctx context.Context) {
	backoff := d.backoffMin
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
		host, err := d.platform.StartHost(ctx, d.record, d.enrollment)
		if err == nil {
			d.host = host
		}
		d.mu.Unlock()
		if err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: starting the host child failed:", err)
		} else {
			// The enrollment credential is offered until a host child reports ready, then never again.
			ready := host.Ready()
			for waiting := true; waiting; {
				select {
				case <-ready:
					d.mu.Lock()
					d.enrollment = nil
					d.mu.Unlock()
					ready = nil
				case <-host.Done():
					waiting = false
				case <-ctx.Done():
					d.stopHost(context.WithoutCancel(ctx))
					return
				}
			}
			d.mu.Lock()
			if d.host == host {
				d.host = nil
			}
			requested := d.stopping[host]
			delete(d.stopping, host)
			d.mu.Unlock()
			if requested {
				backoff = d.backoffMin
				continue // an admin operation stopped it: no crash wait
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

// stopHost stops the running host child, if any, and waits for it.
func (d *paperboatd) stopHost(ctx context.Context) {
	d.mu.Lock()
	host := d.host
	if host != nil {
		d.stopping[host] = true
	}
	d.mu.Unlock()
	if host == nil {
		return
	}
	stopCtx, cancel := context.WithTimeout(ctx, hostStopLimit+5*time.Second)
	defer cancel()
	if err := host.Stop(stopCtx); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: stopping the host child:", err)
	}
	select {
	case <-host.Done():
	case <-stopCtx.Done():
	}
}

// hold stops the host child, runs fn while no host child may start, then lets the supervisor start it again.
func (d *paperboatd) hold(ctx context.Context, fn func() error) error {
	d.mu.Lock()
	d.held++
	d.mu.Unlock()
	d.stopHost(ctx)
	err := fn()
	d.mu.Lock()
	d.held--
	d.mu.Unlock()
	d.nudge()
	return err
}

// hostReady reports the running host child's "ready" line (its work socket listens).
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

// updateReady is P7's ready check: the host child's "ready" line, or offline by choice (AMENDMENT 1 A2).
func (d *paperboatd) updateReady(ctx context.Context) bool { return offline() || d.hostReady(ctx) }

// waitHostReady waits until a host child reports ready or ctx ends (P7's ConfirmOrRollback).
func (d *paperboatd) waitHostReady(ctx context.Context) bool {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		if offline() || d.hostReady(ctx) {
			return true // offline by choice confirms once the admin socket serves (AMENDMENT 1 A2)
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

// --- adminapi.Supervisor ---

func (d *paperboatd) LoginUser() string { return d.current().LoginUser }

func (d *paperboatd) Status(ctx context.Context) adminapi.Status {
	d.mu.Lock()
	running := d.host != nil
	loginUser := d.record.LoginUser
	d.mu.Unlock()
	_, bindingErr := os.Lstat(statedir.RecipeBindingFile())
	// Sessions: TODO(l9-p3) from the host child (AMENDMENT 1 B10); paperboatd never probes the sessions child.
	return adminapi.Status{
		Version: buildinfo.Version, LoginUser: loginUser, Online: !offline(), HostRunning: running,
		HostReady: d.hostReady(ctx), Root: d.platform.Root(), RecipeBound: bindingErr == nil,
	}
}

// SetOnline is pb service start/stop: remove or write root/offline, then start or stop the host child.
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

// Reset stops both children, has the login user empty user/ and re-create its tree (paperboatd never deletes by
// path inside user/, AMENDMENT 1 B8; nothing of the old machine stays, P-10), then starts them again. root/ and the
// install record stay.
func (d *paperboatd) Reset(ctx context.Context, args adminapi.ResetArgs) error {
	return d.hold(ctx, func() error {
		record := d.current()
		if err := d.platform.StopSessions(ctx, record); err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: stopping the sessions child:", err)
		}
		if err := d.platform.PrepareDirs(record); err != nil {
			return err
		}
		op := "wipe"
		if args.KeepSignIn {
			op = "wipe --keep-sign-in"
		}
		if _, err := d.platform.RunUserDir(ctx, record, op, nil); err != nil {
			return fmt.Errorf("clearing this computer's Paperboat state failed: %w", err)
		}
		if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
			return err
		}
		return d.platform.StartSessions(ctx, record)
	})
}

// Repair re-creates the directories (root side by fd, user side as the login user) and restarts the host child.
func (d *paperboatd) Repair(ctx context.Context) error {
	return d.hold(ctx, func() error {
		record := d.current()
		if err := d.platform.PrepareDirs(record); err != nil {
			return err
		}
		if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
			return err
		}
		return d.platform.StartSessions(ctx, record)
	})
}

func (d *paperboatd) UpdateNow(ctx context.Context) (json.RawMessage, error) {
	if !d.platform.Root() {
		return nil, errUnavailableUserMode
	}
	return rootupdate.Now(ctx)
}

func (d *paperboatd) UpdateState(ctx context.Context) (json.RawMessage, error) {
	if !d.platform.Root() {
		return nil, errUnavailableUserMode
	}
	return rootupdate.State()
}

// Uninstall only stops both children and stops restarting them, then answers; the root CLI removes the unit, the
// binary and the state (AMENDMENT 1 D15). In user mode (a container run with --user) the daemon's uid is admin.
func (d *paperboatd) Uninstall(ctx context.Context) error {
	d.mu.Lock()
	d.retired = true
	d.mu.Unlock()
	d.stopHost(ctx)
	return d.platform.StopSessions(ctx, d.current())
}

// SetUser changes the login user: stop both children, hand user/ to the new account (fd walk, no links), record
// it, prepare its directories, start again. Terminals of the old account end.
func (d *paperboatd) SetUser(ctx context.Context, args adminapi.SetUserArgs) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	name := strings.TrimSpace(args.User)
	if name == "" || len(name) > 256 || strings.ContainsAny(name, "/\\\x00\n") {
		return paperboatdRefusal("name an account on this computer")
	}
	next, err := accountRecord(name, d.current())
	if err != nil {
		return err
	}
	return d.hold(ctx, func() error {
		previous := d.current()
		if err := d.platform.StopSessions(ctx, previous); err != nil {
			fmt.Fprintln(d.stderr, "paperboatd: stopping the sessions child:", err)
		}
		if err := d.platform.ChownUserTree(previous, next); err != nil {
			return err
		}
		if err := statedir.WriteInstall(next); err != nil {
			return err
		}
		d.mu.Lock()
		d.record = next
		d.mu.Unlock()
		if err := d.platform.PrepareDirs(next); err != nil {
			return err
		}
		if _, err := d.platform.RunUserDir(ctx, next, "ensure", nil); err != nil {
			return err
		}
		return d.platform.StartSessions(ctx, next)
	})
}

func (d *paperboatd) RecipeBind(ctx context.Context, args adminapi.RecipeBindArgs) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	if len(args.Token) == 0 || len(args.Token) > 4<<10 {
		return paperboatdRefusal("the recipe token is missing or too long")
	}
	return recipeenv.Bind(ctx, args.Token)
}

func (d *paperboatd) RecipeRemove(ctx context.Context) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	return recipeenv.Remove(ctx)
}

// SetChannel is OpSetChannel: the updater decides which names exist (never a URL or path).
func (d *paperboatd) SetChannel(ctx context.Context, args adminapi.SetChannelArgs) error {
	if !d.platform.Root() {
		return errUnavailableUserMode
	}
	return rootupdate.SetChannel(args.Channel)
}

// writeRootFile replaces path in root/ (root-only, so no other account can plant a link there).
func writeRootFile(path string, data []byte) error {
	return atomicfile.Write(path, data, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1})
}

var _ adminapi.Supervisor = (*paperboatd)(nil)

// run is paperboatd after its record is read and its directories exist: the admin socket, the sessions child, the
// host child and the root goroutines, until ctx ends. admin may be nil (the socket could not open).
func (d *paperboatd) run(ctx context.Context, admin net.Listener) {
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
	if admin != nil {
		start("admin socket", func(ctx context.Context) error { return adminapi.Serve(ctx, admin, d) })
	}
	record := d.current()
	root := d.platform.Root()
	if root {
		start("machine guard", func(ctx context.Context) error {
			return machineguard.RunInProcess(ctx, machineguard.InProcessConfig{ControlURL: record.ControlURL, Container: d.container})
		})
	}
	if _, err := d.platform.RunUserDir(ctx, record, "ensure", nil); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: preparing the login user's state failed:", err)
	}
	if err := d.platform.StartSessions(ctx, record); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: starting the sessions child failed:", err)
	}
	hostDone := make(chan struct{})
	go func() {
		defer close(hostDone)
		d.superviseHost(ctx)
	}()
	if root {
		start("updater", func(ctx context.Context) error {
			return rootupdate.Run(ctx, rootupdate.Deps{
				Restart: d.platform.Restart,
				// TODO(l9-p3): the machine ID and "signed in" come from the host child (paperboatd never reads
				// user/); until then cohorts use P7's random root-owned ID and eligibility is "host child ready".
				MachineID:    func(context.Context) (string, error) { return "", nil },
				Eligible:     d.hostReady,
				LoginUserSID: record.SID,
			})
		})
		// After the admin socket serves and the host child was started; ready is the host child's "ready" line.
		// A failed confirmation or restore is logged by start and paperboatd keeps serving (never a crash loop).
		start("update confirmation", func(ctx context.Context) error { return rootupdate.ConfirmOrRollback(ctx, d.updateReady) })
		start("recipe ENV", func(ctx context.Context) error {
			return recipeenv.Run(ctx, recipeenv.Deps{ControlURL: record.ControlURL})
		})
	}
	<-hostDone
	background.Wait()
}
