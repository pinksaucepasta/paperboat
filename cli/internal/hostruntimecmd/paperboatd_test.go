package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/rootupdate"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type fakeHost struct {
	ready, done chan struct{}
	sessions    chan struct{}
	answers     chan error // AnswerSessions' answers, buffered
	once        sync.Once
	stops       int
	retires     int
	stopErr     error // Stop's answer (the child still exits)
	code        int   // ExitCode's answer; 0 means 1 (a crash). Set before exit().
	mu          sync.Mutex
}

func newFakeHost() *fakeHost {
	return &fakeHost{ready: make(chan struct{}), done: make(chan struct{}), sessions: make(chan struct{}, 1), answers: make(chan error, 8)}
}

func (h *fakeHost) Ready() <-chan struct{}    { return h.ready }
func (h *fakeHost) Sessions() <-chan struct{} { return h.sessions }
func (h *fakeHost) AnswerSessions(err error) error {
	h.answers <- err
	return nil
}
func (h *fakeHost) Done() <-chan struct{} { return h.done }
func (h *fakeHost) ExitCode() int {
	if h.code != 0 {
		return h.code
	}
	return 1
}
func (h *fakeHost) exit() { h.once.Do(func() { close(h.done) }) }
func (h *fakeHost) Retire() error {
	h.mu.Lock()
	h.retires++
	h.mu.Unlock()
	return nil
}
func (h *fakeHost) Stop(context.Context) error {
	h.mu.Lock()
	h.stops++
	h.mu.Unlock()
	h.exit()
	return h.stopErr
}

type fakePlatform struct {
	mu           sync.Mutex
	root         bool
	crash        bool  // every host child exits at once
	parkErr      error // ParkUserDir's answer
	repairSSHErr error // RepairManagedSSH's answer
	hostStopErr  error // every host child's Stop answer
	ensureErr    error // RunUserDir("ensure")'s answer
	startErr     error // StartHost's answer while set
	keepAwakeErr error // KeepAwake's answer
	sessionsErr  error // StartSessions' answer
	keepAwakes   []bool
	calls        []string
	hosts        []*fakeHost
	starts       []time.Time
	enrollments  [][]byte
}

func (p *fakePlatform) record(call string) {
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.mu.Unlock()
}

func (p *fakePlatform) Root() bool                         { return p.root }
func (p *fakePlatform) PrepareDirs(statedir.Install) error { p.record("prepare"); return nil }
func (p *fakePlatform) Restart(context.Context) error      { p.record("restart"); return nil }
func (p *fakePlatform) KeepAwake(_ context.Context, on bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keepAwakes = append(p.keepAwakes, on)
	return p.keepAwakeErr
}
func (p *fakePlatform) StartSessions(context.Context, statedir.Install) error {
	p.record("start-sessions")
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sessionsErr
}
func (p *fakePlatform) RepairManagedSSH(context.Context, statedir.Install) error {
	p.record("repair-ssh")
	return p.repairSSHErr
}
func (p *fakePlatform) StopSessions(context.Context, statedir.Install) error {
	p.record("stop-sessions")
	return nil
}
func (p *fakePlatform) RunUserDir(_ context.Context, _ statedir.Install, op string, _ []byte) ([]byte, error) {
	p.record("userdir " + op)
	if op == "ensure" {
		return nil, p.ensureErr
	}
	return nil, nil
}
func (p *fakePlatform) RestoreUserDir() error { p.record("restore"); return nil }

func (p *fakePlatform) ParkUserDir() error {
	p.record("park")
	return p.parkErr
}
func (p *fakePlatform) StartHost(_ context.Context, _ statedir.Install, enrollment []byte) (supervisor.HostChild, error) {
	host := newFakeHost()
	host.stopErr = p.hostStopErr
	p.mu.Lock()
	if p.startErr != nil {
		defer p.mu.Unlock()
		p.calls = append(p.calls, "start-host-failed")
		return nil, p.startErr
	}
	p.calls = append(p.calls, "start-host")
	p.hosts = append(p.hosts, host)
	p.starts = append(p.starts, time.Now())
	p.enrollments = append(p.enrollments, enrollment)
	crash := p.crash
	p.mu.Unlock()
	if crash {
		host.exit()
	}
	return host, nil
}

func (p *fakePlatform) snapshot() (calls []string, hosts []*fakeHost, starts []time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.calls...), append([]*fakeHost(nil), p.hosts...), append([]time.Time(nil), p.starts...)
}

func (p *fakePlatform) clearCalls() {
	p.mu.Lock()
	p.calls = nil
	p.mu.Unlock()
}

func testPaperboatd(t *testing.T, platform *fakePlatform) *paperboatd {
	t.Helper()
	t.Setenv(localtestroot.EnvName, t.TempDir())
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	d := newPaperboatd(platform, statedir.Install{LoginUser: "alice", UID: 1000, GID: 1000, Home: "/home/alice"}, io.Discard, io.Discard)
	d.backoffMin, d.backoffMax = 20*time.Millisecond, 80*time.Millisecond
	d.removeRecipe = func(context.Context) error { platform.record("recipe-remove"); return nil }
	d.serviceDisabled = func(context.Context) bool { return false } // never the test host's own service manager
	d.newWatchdog = func() (watchdogNotifier, error) { return nil, nil }
	d.refreshManuals = func() error { return nil }                              // never the test host's /usr/local/share/man
	d.ensureTray = func(context.Context, statedir.Install) error { return nil } // never the test host's /usr/lib/paperboat
	d.gate = nil                                                                // never the test host's own host child
	return d
}

func supervise(t *testing.T, d *paperboatd) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); d.superviseHost(ctx) }()
	return func() { cancel(); <-done }
}

func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if condition() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// A host child that asks for the sessions process gets paperboatd's own start (StartSessions, which logs where the
// boot start does), before and after it reported ready; a request within a second of the last start runs when the
// second is over (not lost), and requests in between are one start.
func TestPaperboatdStartsTheSessionsProcessTheHostChildAsksFor(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	_, hosts, _ := platform.snapshot()
	sessionStarts := func() int {
		calls, _, _ := platform.snapshot()
		n := 0
		for _, call := range calls {
			if call == "start-sessions" {
				n++
			}
		}
		return n
	}
	hosts[0].sessions <- struct{}{}
	waitFor(t, "the requested sessions start", func() bool { return sessionStarts() == 1 })
	if answer := <-hosts[0].answers; answer != nil {
		t.Fatalf("a started sessions process was answered %v", answer)
	}
	close(hosts[0].ready)
	asked := time.Now()
	hosts[0].sessions <- struct{}{}
	time.Sleep(200 * time.Millisecond)
	hosts[0].sessions <- struct{}{}
	time.Sleep(200 * time.Millisecond)
	if n := sessionStarts(); n != 1 {
		t.Fatalf("a request within a second started the sessions process at once (%d starts)", n)
	}
	waitFor(t, "the deferred sessions start", func() bool { return sessionStarts() == 2 })
	if answer := <-hosts[0].answers; answer != nil {
		t.Fatalf("the deferred start was answered %v", answer)
	}
	if waited := time.Since(asked); waited < 500*time.Millisecond {
		t.Fatalf("the deferred start came after %s; want the rest of the second", waited)
	}
	time.Sleep(1200 * time.Millisecond)
	if n := sessionStarts(); n != 2 {
		t.Fatalf("the requests within one second gave %d starts; want 2 in all", n)
	}
}

// Requests that keep coming double the gap between the starts they get, to five minutes; a quiet spell resets it.
func TestSessionsRequestsBackOffWhileTheyKeepComing(t *testing.T) {
	gap := time.Second
	for _, want := range []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second} {
		if gap = nextSessionsGap(gap, gap); gap != want {
			t.Fatalf("a start right after the gap gave %s; want %s", gap, want)
		}
	}
	for range 20 {
		gap = nextSessionsGap(gap, gap)
	}
	if gap != sessionsGapMax {
		t.Fatalf("the gap grew to %s; want it capped at %s", gap, sessionsGapMax)
	}
	if gap = nextSessionsGap(gap, 2*gap); gap != time.Second {
		t.Fatalf("a start after a quiet spell gave %s; want a second again", gap)
	}
}

// A sessions start the host child asked for that fails is answered with its step and cause, so hostd fails at once
// with them instead of waiting for an endpoint that never comes.
func TestPaperboatdAnswersAFailedSessionsStartWithItsCause(t *testing.T) {
	platform := &fakePlatform{sessionsErr: errors.New("loading the login user's profile: Access is denied.")}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	_, hosts, _ := platform.snapshot()
	hosts[0].sessions <- struct{}{}
	select {
	case answer := <-hosts[0].answers:
		if answer == nil || !strings.Contains(answer.Error(), "starting the sessions process failed: loading the login user's profile: Access is denied.") {
			t.Fatalf("the failed start was answered %v; want its step and cause", answer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the failed sessions start was not answered")
	}
}

// A host child that keeps crashing is started again after 20, 40, 80, 80 ms (doubling, capped), not in a loop.
func TestPaperboatdRestartsACrashingHostWithBackoff(t *testing.T) {
	platform := &fakePlatform{crash: true}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	waitFor(t, "five starts", func() bool { _, _, starts := platform.snapshot(); return len(starts) >= 5 })
	stop()
	_, _, starts := platform.snapshot()
	want := []time.Duration{20 * time.Millisecond, 40 * time.Millisecond, 80 * time.Millisecond, 80 * time.Millisecond}
	for i, minimum := range want {
		if gap := starts[i+1].Sub(starts[i]); gap < minimum {
			t.Fatalf("restart %d came after %s; want at least %s (gaps %v)", i+1, gap, minimum, starts)
		}
	}
	if gap := starts[4].Sub(starts[3]); gap > time.Second {
		t.Fatalf("the backoff is not capped: %s", gap)
	}
}

// root/offline present: no host child starts; going online starts it; going offline stops it and writes the flag.
func TestPaperboatdHonoursTheOfflineFlag(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	if err := os.WriteFile(statedir.OfflineFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stop := supervise(t, d)
	defer stop()
	time.Sleep(100 * time.Millisecond)
	if _, hosts, _ := platform.snapshot(); len(hosts) != 0 {
		t.Fatalf("a host child started while offline")
	}
	if status := d.Status(context.Background()); status.Online {
		t.Fatalf("status online while root/offline exists: %+v", status)
	}
	if err := d.SetOnline(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if err := d.SetOnline(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	_, hosts, _ := platform.snapshot()
	if hosts[0].stops != 1 {
		t.Fatalf("going offline did not stop the host child")
	}
	if _, err := os.Lstat(statedir.OfflineFile()); err != nil {
		t.Fatalf("going offline wrote no flag: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if _, hosts, _ := platform.snapshot(); len(hosts) != 1 {
		t.Fatalf("the host child started again while offline (%d starts)", len(hosts))
	}
}

// Reset stops the host and sessions children, has the login user wipe and re-create user/, then starts both again;
// a host child stopped on purpose starts again without the crash wait.
func TestPaperboatdResetOrder(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.backoffMin = time.Hour // a crash wait would hang the test
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	platform.clearCalls()
	if err := d.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the host child again", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 2 })
	calls, hosts, _ := platform.snapshot()
	want := []string{"stop-sessions", "recipe-remove", "prepare", "userdir wipe", "userdir ensure", "start-sessions", "start-host"}
	if strings.Join(calls, ",") != strings.Join(want, ",") || hosts[0].stops != 1 {
		t.Fatalf("reset ran %q (host stops %d); want %q after stopping the host", calls, hosts[0].stops, want)
	}
}

// A reset whose host child does not stop, or that fails before the wipe, removes nothing and says so (state_kept), so
// pb reset tells the user their sign-in was kept; one that fails after the wipe never claims that.
func TestPaperboatdResetKeepsStateWhenItFailsBeforeTheWipe(t *testing.T) {
	for _, test := range []struct {
		name     string
		platform *fakePlatform
		recipe   error
		kept     bool
	}{
		{name: "host child does not stop", platform: &fakePlatform{root: true, hostStopErr: errors.New("still running")}, kept: true},
		{name: "recipe ENV removal fails", platform: &fakePlatform{root: true}, recipe: errors.New("locked"), kept: true},
		{name: "re-creating user/ fails after the wipe", platform: &fakePlatform{root: true, ensureErr: errors.New("disk full")}},
	} {
		d := testPaperboatd(t, test.platform)
		d.backoffMin = time.Hour // a crash wait would hang the test
		if test.recipe != nil {
			d.removeRecipe = func(context.Context) error { return test.recipe }
		}
		stop := supervise(t, d)
		waitFor(t, "the host child", func() bool { _, hosts, _ := test.platform.snapshot(); return len(hosts) == 1 })
		err := d.Reset(context.Background())
		stop()
		calls, _, _ := test.platform.snapshot()
		if err == nil || errors.Is(err, adminapi.ErrStateKept) != test.kept {
			t.Fatalf("%s: err %v, want state kept %v", test.name, err, test.kept)
		}
		if test.kept && slices.Contains(calls, "userdir wipe") {
			t.Fatalf("%s: user/ was wiped although the reset failed before the wipe: %q", test.name, calls)
		}
	}
}

// Repair (pb doctor --repair) re-creates the directories, restarts the host child, then repairs the managed sshd
// outside the hold, so a slow sshd repair never keeps the host child down; an sshd failure is repair's answer.
func TestPaperboatdRepairAlsoRepairsManagedSSH(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.backoffMin = time.Hour // a crash wait would hang the test
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	platform.clearCalls()
	if err := d.Repair(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls, _, _ := platform.snapshot()
	calls = slices.DeleteFunc(calls, func(call string) bool { return call == "start-host" }) // restarts concurrently
	if want := []string{"prepare", "userdir ensure", "start-sessions", "repair-ssh"}; !slices.Equal(calls, want) {
		t.Fatalf("repair ran %q; want %q", calls, want)
	}
	platform.repairSSHErr = errors.New("PaperboatSshd could not be repaired")
	if err := d.Repair(context.Background()); !errors.Is(err, platform.repairSSHErr) {
		t.Fatalf("a failed sshd repair was not reported: %v", err)
	}
}

// Uninstall stops both children and never starts the host child again (the root CLI then removes everything).
func TestPaperboatdUninstallStopsBothChildrenForGood(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	d.backoffMin = 10 * time.Millisecond
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if err := d.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	calls, hosts, _ := platform.snapshot()
	if len(hosts) != 1 || hosts[0].stops != 1 || len(calls) < 2 || calls[len(calls)-2] != "stop-sessions" || calls[len(calls)-1] != "recipe-remove" {
		t.Fatalf("after uninstall: %d hosts, %d stops, calls %q", len(hosts), hosts[0].stops, calls)
	}
}

func second[T any](_ T, err error) error { return err }

// Root-only operations answer unavailable in user mode; a recipe token is bounded.
func TestPaperboatdRootOnlyOperations(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: false})
	ctx := context.Background()
	for name, err := range map[string]error{
		"set-user":    d.SetUser(ctx, adminapi.SetUserArgs{User: "bob"}),
		"recipe-bind": second(d.RecipeBind(ctx, adminapi.RecipeBindArgs{Token: "pbr_x"})),
		"trust":       d.Trust(ctx),
	} {
		if !errors.Is(err, errUnavailableUserMode) {
			t.Fatalf("%s in user mode: %v", name, err)
		}
	}
	if _, err := d.UpdateNow(ctx); !errors.Is(err, errUnavailableUserMode) {
		t.Fatalf("update-now in user mode: %v", err)
	}
	root := testPaperboatd(t, &fakePlatform{root: true})
	if _, err := root.RecipeBind(ctx, adminapi.RecipeBindArgs{Token: strings.Repeat("x", 5<<10)}); err == nil {
		t.Fatal("recipe-bind took a 5 KiB token")
	}
}

// The enrollment credential goes to host children on stdin until one reports ready (enrolled), then never again;
// the platform drops its kept copy only then.
func TestPaperboatdEnrollmentGoesToTheFirstHostOnly(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	d.enrollment = []byte(`{"enrollment_credential":"pbe_x"}`)
	var confirmed atomic.Int32 // Windows removes root\enrollment.json here, not at the first start (win-diff-1 W3)
	d.enrollmentConfirmed = func() { confirmed.Add(1) }
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if err := d.RestartHost(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Not ready yet (it may have died before enrolling): the next child is offered the credential again.
	_, hosts, _ := platform.snapshot()
	waitFor(t, "the second host child", func() bool { _, hosts, _ = platform.snapshot(); return len(hosts) == 2 })
	close(hosts[1].ready)
	waitFor(t, "the credential dropped", func() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.enrollment == nil })
	if got := confirmed.Load(); got != 1 {
		t.Fatalf("the enrollment was confirmed %d times before the third child, want once (at the ready)", got)
	}
	if err := d.RestartHost(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the third host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 3 })
	platform.mu.Lock()
	defer platform.mu.Unlock()
	want := `{"enrollment_credential":"pbe_x"}`
	if string(platform.enrollments[0]) != want || string(platform.enrollments[1]) != want || platform.enrollments[2] != nil {
		t.Fatalf("enrollments = %q", platform.enrollments)
	}
}

// Every start runs the sessions child (it adopts itself: a second copy exits on its lock) and prepares user/ as
// the login user; status reports ready from the host child's ready line only.
func TestPaperboatdRunStartsSessionsAndReportsReady(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	// The installer's marker for the previous paperboatd's stop is spent once this one serves.
	if err := os.WriteFile(statedir.RestartingFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	admin, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { defer close(done); d.run(ctx, admin) }()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if _, err := os.Lstat(statedir.RestartingFile()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restart marker after start: %v, want removed", err)
	}
	calls, hosts, _ := platform.snapshot()
	if strings.Join(calls[:2], ",") != "userdir ensure,start-sessions" {
		t.Fatalf("start ran %q", calls)
	}
	if d.Status(ctx).HostReady {
		t.Fatal("ready before the host child said so")
	}
	close(hosts[0].ready)
	if status := d.Status(ctx); !status.HostReady || !status.HostRunning || !d.hostReady(ctx) {
		t.Fatalf("status after ready = %+v", status)
	}
	cancel()
	<-done
	if hosts[0].stops != 1 {
		t.Fatal("stopping paperboatd did not stop the host child")
	}
}

// sshPlatform records what paperboatd hands PaperboatSshd's writer (supervisor.SSHKeys).
type sshPlatform struct {
	*fakePlatform
	writes  int
	keys    []string
	revoked []string
	fail    error // the write fails, writing nothing
}

func (p *sshPlatform) ReconcileSSHAuthorizedKeys(_ context.Context, keys []string, _ string, revoked []string) (bool, error) {
	if p.fail != nil {
		return false, p.fail
	}
	p.writes++
	p.keys, p.revoked = keys, revoked
	return true, nil
}

// OpSSHAuthorizedKeys goes to a platform that keeps sshd's keys (Windows) after the bounds check; others answer
// unavailable. OpUpdateSettings is root-only.
func TestPaperboatdSSHKeysAndUpdateSettings(t *testing.T) {
	// The test's root/update is this user's, not root's: user mode trusts it as an install's root-owned one.
	t.Setenv(usermode.Env, "1")
	platform := &sshPlatform{fakePlatform: &fakePlatform{root: true}}
	d := testPaperboatd(t, platform.fakePlatform)
	d.platform = platform
	if err := d.SSHAuthorizedKeys(context.Background(), adminapi.SSHAuthorizedKeysArgs{}); err != nil || platform.writes != 1 || platform.keys != nil {
		t.Fatalf("removing every CA: %v (%d writes, keys %v)", err, platform.writes, platform.keys)
	}
	args := adminapi.SSHAuthorizedKeysArgs{Signed: "header.claims.signature"}
	if err := d.SSHAuthorizedKeys(context.Background(), adminapi.SSHAuthorizedKeysArgs{Signed: strings.Repeat("a", wire.MaxCASetTokenBytes+1)}); err == nil || platform.writes != 1 {
		t.Fatal("an oversized CA set was accepted")
	}
	plain := testPaperboatd(t, &fakePlatform{root: true})
	if err := plain.SSHAuthorizedKeys(context.Background(), args); !errors.Is(err, errNoSSHKeys) {
		t.Fatalf("a platform without sshd keys: %v", err)
	}
	enabled := false
	user := testPaperboatd(t, &fakePlatform{root: false})
	if err := user.UpdateSettings(context.Background(), adminapi.UpdateSettingsArgs{Enabled: &enabled}); !errors.Is(err, errUnavailableUserMode) {
		t.Fatalf("update settings in user mode: %v", err)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		// The update state directory must be the service's own (rootupdate): here the test's account owns root/, which
		// the trusted-owner rule accepts only in user mode.
		t.Setenv(usermode.Env, "1")
	}
	trustedRootForTest(t) // Windows: root\ laid out as paperboatd's (elevated pass); the update state must be the service's own
	if err := plain.UpdateSettings(context.Background(), adminapi.UpdateSettingsArgs{Enabled: &enabled}); err != nil {
		t.Fatal(err)
	}
	if saved, err := rootupdate.LoadSettings(true); err != nil || saved.Enabled {
		t.Fatalf("saved settings = %+v, %v; want automatic updates off", saved, err)
	}
}

// With no root/update/settings.json, automatic updates follow the running build: on for an official release, off for a
// custom build (PLAN F14-06, what pb install prints). `pb update settings --time` on a fresh machine keeps that default,
// and an owner's saved off stays off on an official build.
func TestPaperboatdAutomaticUpdatesDefaultByDistribution(t *testing.T) {
	t.Setenv(usermode.Env, "1") // the test's root/update is this user's: user mode trusts it as the service's own
	previous := buildinfo.Distribution
	t.Cleanup(func() { buildinfo.Distribution = previous })
	fresh := func(t *testing.T, distribution string) *paperboatd {
		buildinfo.Distribution = distribution
		d := testPaperboatd(t, &fakePlatform{root: true})
		trustedRootForTest(t) // Windows: root\ laid out as paperboatd's (elevated pass)
		return d
	}
	for _, tc := range []struct {
		distribution string
		want         bool
	}{{installsource.Official, true}, {installsource.Custom, false}} {
		t.Run(tc.distribution, func(t *testing.T) {
			d := fresh(t, tc.distribution)
			if d.automaticDefault != tc.want {
				t.Fatalf("automatic default = %t, want %t", d.automaticDefault, tc.want)
			}
			// The updater run wires must report the same default through State while no settings.json exists:
			// run's Deps.AutomaticDefault is the only path from this build's distribution to the updater, and
			// UpdateSettings below would mask a miswired Run with its own saved file.
			if _, err := os.Lstat(filepath.Join(statedir.UpdateDir(), "settings.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("settings.json before the Run-wired updater check: %v; want absent", err)
			}
			d.serve = func(ctx context.Context, _ net.Listener, _ adminapi.Supervisor) error { <-ctx.Done(); return nil }
			d.failClosed = func(context.Context) error { return nil }
			d.notifyReady = func() error { return nil }
			d.runGuard = func(ctx context.Context, _ machineguard.Config) error { <-ctx.Done(); return nil }
			runCtx, cancelRun := context.WithCancel(context.Background())
			runDone := make(chan struct{})
			go func() { defer close(runDone); d.run(runCtx, nil) }()
			cancelRun()
			<-runDone // run waited for the updater goroutine, which stores its Deps before running: this State is the Run-wired one
			raw, err := d.UpdateState(context.Background())
			var state rootupdate.Status
			if err != nil || json.Unmarshal(raw, &state) != nil {
				t.Fatalf("Run-wired updater State: %v (%s)", err, raw)
			}
			if state.Automatic != tc.want {
				t.Fatalf("Run-wired updater State().Automatic = %t, want %t (distribution %q, settings.json absent)", state.Automatic, tc.want, tc.distribution)
			}
			if err := d.UpdateSettings(context.Background(), adminapi.UpdateSettingsArgs{LocalTime: "05:00"}); err != nil {
				t.Fatal(err)
			}
			if saved, err := rootupdate.LoadSettings(!tc.want); err != nil || saved.Enabled != tc.want || saved.LocalTime != "05:00" {
				t.Fatalf("saved settings = %+v, %v; want automatic %t at 05:00", saved, err, tc.want)
			}
		})
	}
	t.Run("saved off wins", func(t *testing.T) {
		d := fresh(t, installsource.Official)
		off := false
		if err := d.UpdateSettings(context.Background(), adminapi.UpdateSettingsArgs{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
		if err := d.UpdateSettings(context.Background(), adminapi.UpdateSettingsArgs{LocalTime: "06:00"}); err != nil {
			t.Fatal(err)
		}
		if saved, err := rootupdate.LoadSettings(true); err != nil || saved.Enabled || saved.LocalTime != "06:00" {
			t.Fatalf("saved settings = %+v, %v; want automatic off at 06:00", saved, err)
		}
	})
}

// Only a rollback ends paperboatd (exit 1); any other update error is logged and it keeps serving.
func TestPaperboatdRolledBackStopsOnlyOnRollback(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	stopped := false
	d.stopRun = func() { stopped = true }
	_ = d.rolledBack(errors.New("download failed"))
	if stopped || d.exitCode.Load() != 0 {
		t.Fatal("an ordinary update error stopped paperboatd")
	}
	_ = d.rolledBack(fmt.Errorf("confirm: %w", rootupdate.ErrRolledBack))
	if !stopped || d.exitCode.Load() != 1 {
		t.Fatal("a rollback did not stop paperboatd with status 1")
	}
}

// S10/P3 (e2e update matrix): a machine whose paperboatd service the owner disabled is not eligible for the automatic
// updater, and the host is not even asked; `pb update --from` (Now, ApplySupplied) does not read Eligible.
func TestPaperboatdUpdateEligibleLeavesADisabledService(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	asked := 0
	d.serviceDisabled = func(context.Context) bool { asked++; return true }
	if d.updateEligible(context.Background()) || asked != 1 {
		t.Fatalf("disabled service: eligible %v, probe asked %d times", d.updateEligible(context.Background()), asked)
	}
}

// Without a ready host child the updater sees no machine and the machine is not eligible.
func TestPaperboatdUpdateIdentityNeedsAReadyHost(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	if id, err := d.updateMachineID(context.Background()); id != "" || err != nil || d.updateEligible(context.Background()) {
		t.Fatalf("machine %q, %v, eligible %v without a host child", id, err, d.updateEligible(context.Background()))
	}
}

// The admin socket is the control plane: if Serve returns while paperboatd runs, run ends with exit 78 so the
// service manager restarts paperboatd, never a headless daemon.
func TestPaperboatdExitsWhenTheAdminSocketStops(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	d.serve = func(context.Context, net.Listener, adminapi.Supervisor) error { return errors.New("accept failed") }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.stopRun = cancel
	done := make(chan struct{})
	go func() { defer close(done); d.run(ctx, nil) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run kept going without its admin socket")
	}
	if code := d.exitCode.Load(); code != paperboatdExitConfig {
		t.Fatalf("exit code %d, want %d", code, paperboatdExitConfig)
	}
}

// The updater's restart waits for a running admin operation, so it never lands between set-user's chown and
// its record write.
func TestPaperboatdRestartWaitsForAnAdminOperation(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	inside, release := make(chan struct{}), make(chan struct{})
	held := make(chan error, 1)
	go func() {
		held <- d.hold(context.Background(), func() error { close(inside); <-release; return nil })
	}()
	<-inside
	restarted := make(chan struct{})
	go func() { _ = d.restartSerialized(context.Background()); close(restarted) }()
	select {
	case <-restarted:
		t.Fatal("restart ran inside an admin operation")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	select {
	case <-restarted:
	case <-time.After(5 * time.Second):
		t.Fatal("restart never ran after the operation")
	}
}

// Paused (rootupdate) spans the whole deliberate gap: set before an admin operation stops the host child, still set
// after the hold returns while the new child is not ready, cleared by its ready line, or by a crash.
func TestPaperboatdPausedSpansTheDeliberateGap(t *testing.T) {
	platform := &fakePlatform{}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	defer stop()
	host := func(i int) *fakeHost {
		waitFor(t, fmt.Sprintf("host child %d", i+1), func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) > i })
		_, hosts, _ := platform.snapshot()
		return hosts[i]
	}
	close(host(0).ready)
	if err := d.RestartHost(context.Background()); err != nil {
		t.Fatal(err)
	}
	second := host(1)
	if !d.updatePaused() {
		t.Fatal("not paused while the restarted host child is not ready yet")
	}
	close(second.ready)
	waitFor(t, "the pause to end at the ready line", func() bool { return !d.updatePaused() })
	if err := d.RestartHost(context.Background()); err != nil {
		t.Fatal(err)
	}
	third := host(2)
	if !d.updatePaused() {
		t.Fatal("not paused after the second restart")
	}
	third.exit() // a crash before its ready line
	waitFor(t, "a crash to end the pause", func() bool { return !d.updatePaused() })
}

// Trust re-runs the in-process guard's browser trust; a trust still waiting at the screen is the admin API's
// ErrTrustPending (the CLI prints the approve-at-the-computer message), anything else passes through.
func TestPaperboatdTrust(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	var result error
	d.trust = func(context.Context) error { return result }
	if err := d.Trust(context.Background()); err != nil {
		t.Fatal(err)
	}
	result = fmt.Errorf("guard: %w", machineguard.ErrTrustPending)
	if err := d.Trust(context.Background()); !errors.Is(err, adminapi.ErrTrustPending) {
		t.Fatalf("pending trust = %v", err)
	}
	result = errors.New("keychain failed")
	if err := d.Trust(context.Background()); err == nil || errors.Is(err, adminapi.ErrTrustPending) {
		t.Fatalf("failed trust = %v", err)
	}
}

// UpdateFrom (administrator) passes an absolute, clean release path and force to rootupdate; anything else is
// refused before rootupdate opens a file; user mode has no updater.
func TestPaperboatdUpdateFrom(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true})
	var gotPath string
	var gotForce bool
	d.applySupplied = func(_ context.Context, path string, force bool) (json.RawMessage, error) {
		gotPath, gotForce = path, force
		return json.RawMessage(`{"changed":true}`), nil
	}
	release := filepath.Join(t.TempDir(), "pb")
	if answer, err := d.UpdateFrom(context.Background(), adminapi.UpdateFromArgs{Path: release, Force: true}); err != nil || gotPath != release || !gotForce || string(answer) != `{"changed":true}` {
		t.Fatalf("update-from: %s, %v (path %q force %v)", answer, err, gotPath, gotForce)
	}
	for _, path := range []string{"pb", "", release + "/../pb"} {
		gotPath = ""
		if _, err := d.UpdateFrom(context.Background(), adminapi.UpdateFromArgs{Path: path}); err == nil || gotPath != "" {
			t.Fatalf("update-from %q was not refused before rootupdate (%v)", path, err)
		}
	}
	user := testPaperboatd(t, &fakePlatform{root: false})
	if _, err := user.UpdateFrom(context.Background(), adminapi.UpdateFromArgs{Path: release}); !errors.Is(err, errUnavailableUserMode) {
		t.Fatalf("update-from in user mode: %v", err)
	}
}

// Windows records are UID -1 on both sides, so only their SIDs tell two accounts apart; Unix records have no SID.
func TestSameLoginUser(t *testing.T) {
	for name, tc := range map[string]struct {
		next, current statedir.Install
		want          bool
	}{
		"unix same uid":      {statedir.Install{UID: 1000}, statedir.Install{UID: 1000}, true},
		"unix other uid":     {statedir.Install{UID: 1001}, statedir.Install{UID: 1000}, false},
		"windows same sid":   {statedir.Install{UID: -1, SID: "S-1-5-21-1"}, statedir.Install{UID: -1, SID: "S-1-5-21-1"}, true},
		"windows other sid":  {statedir.Install{UID: -1, SID: "S-1-5-21-2"}, statedir.Install{UID: -1, SID: "S-1-5-21-1"}, false},
		"windows no current": {statedir.Install{UID: -1, SID: "S-1-5-21-2"}, statedir.Install{UID: -1}, false},
	} {
		if got := sameLoginUser(tc.next, tc.current); got != tc.want {
			t.Errorf("%s: sameLoginUser = %v, want %v", name, got, tc.want)
		}
	}
}

// The policy the host child handed over is saved (pending before the platform applies it, applied or error after),
// answered as paperboatd observed it, and applied again at the next start before any host child has resolved one.
func TestKeepAwakePersistsAndAppliesAtStart(t *testing.T) {
	rootStateForTest(t)
	ctx := context.Background()
	platform := &fakePlatform{root: true}
	d := newPaperboatd(platform, statedir.Install{LoginUser: "alice", UID: 1000, GID: 1000, Home: "/home/alice"}, io.Discard, io.Discard)
	saved := func() keepAwakeRecord {
		t.Helper()
		data, err := statedir.ReadRootFile(keepAwakeFile(), 4<<10)
		var record keepAwakeRecord
		if err != nil || json.Unmarshal(data, &record) != nil {
			t.Fatalf("saved policy: %v", err)
		}
		return record
	}
	seen, err := d.KeepAwake(ctx, adminapi.KeepAwakeArgs{On: true, Version: 4})
	if err != nil || !seen.On || seen.Version != 4 || seen.Status != "applied" || seen.ObservedAt.IsZero() {
		t.Fatalf("observation = %+v, %v", seen, err)
	}
	if got := saved(); !got.On || got.Version != 4 || got.Status != "applied" || got.ObservedAt.IsZero() {
		t.Fatalf("saved = %+v", got)
	}
	// A failing platform: the error is the observation, and it is saved.
	platform.keepAwakeErr = errors.New("logind refused")
	seen, err = d.KeepAwake(ctx, adminapi.KeepAwakeArgs{On: true, Version: 5})
	if err != nil || seen.Status != "error" || seen.ErrorCode != keepAwakeApplyFailed || seen.Version != 5 {
		t.Fatalf("failed apply: %+v, %v", seen, err)
	}
	if got := saved(); got.Status != "error" || got.ErrorCode != keepAwakeApplyFailed || got.Version != 5 {
		t.Fatalf("saved after failure = %+v", got)
	}
	// A new paperboatd (the same state directory) applies the saved policy at start; nothing for allow-sleep.
	platform.keepAwakeErr = nil
	if _, err := d.KeepAwake(ctx, adminapi.KeepAwakeArgs{On: true, Version: 6}); err != nil {
		t.Fatal(err)
	}
	platform.keepAwakes = nil
	restarted := newPaperboatd(platform, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard)
	restarted.restoreKeepAwake(ctx)
	if len(platform.keepAwakes) != 1 || !platform.keepAwakes[0] || restarted.keepAwake.Version != 6 {
		t.Fatalf("start applied %v, record %+v", platform.keepAwakes, restarted.keepAwake)
	}
	if _, err := d.KeepAwake(ctx, adminapi.KeepAwakeArgs{On: false, Version: 7}); err != nil {
		t.Fatal(err)
	}
	platform.keepAwakes = nil
	newPaperboatd(platform, statedir.Install{LoginUser: "alice"}, io.Discard, io.Discard).restoreKeepAwake(ctx)
	if len(platform.keepAwakes) != 0 {
		t.Fatalf("allow-sleep was applied at start: %v", platform.keepAwakes)
	}
}

// L15: pb install restarts paperboatd's unit over a running install. The installer's fresh root/restarting marker
// makes the stopping paperboatd leave its host child running (it reads EOF when paperboatd exits and hands over to
// the next host child); any other stop, or a stale marker, still stops the host child.
func TestPaperboatdInstallRestartLeavesTheHostChildToHandOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		age       time.Duration // marker age; <0: no marker
		wantStops int
	}{
		{"fresh marker", 0, 0},
		{"stale marker", 2 * installRestartWindow, 1},
		{"no marker", -1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			platform := &fakePlatform{root: true}
			d := testPaperboatd(t, platform)
			stop := supervise(t, d)
			waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
			if tc.age >= 0 {
				if err := os.WriteFile(statedir.RestartingFile(), nil, 0o600); err != nil {
					t.Fatal(err)
				}
				at := time.Now().Add(-tc.age)
				if err := os.Chtimes(statedir.RestartingFile(), at, at); err != nil {
					t.Fatal(err)
				}
			}
			stop()
			_, hosts, _ := platform.snapshot()
			if hosts[0].stops != tc.wantStops || hosts[0].retires != 1-tc.wantStops {
				t.Fatalf("host child stops = %d, retires = %d; want %d stops", hosts[0].stops, hosts[0].retires, tc.wantStops)
			}
		})
	}
}

type syncWriter struct {
	mu sync.Mutex
	b  strings.Builder
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}
func (w *syncWriter) String() string { w.mu.Lock(); defer w.mu.Unlock(); return w.b.String() }

// A host child that runs but never says ready is logged (Windows 2026-12-14: its line was lost and nothing said so).
func TestPaperboatdLogsAHostChildThatNeverReportsReady(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	logged := &syncWriter{}
	d.stderr, d.readyWarnAfter = logged, 20*time.Millisecond
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the not-ready line", func() bool {
		return strings.Contains(logged.String(), "the host child is running but has not reported ready after 20ms")
	})
}

// L15: the updater's restart (exec in place, or exit for the service manager) tells the running host child to hand
// over first, so the next paperboatd's host child takes its listeners over instead of the machine going dark.
func TestPaperboatdUpdaterRestartRetiresTheHostChild(t *testing.T) {
	platform := &fakePlatform{root: true}
	d := testPaperboatd(t, platform)
	stop := supervise(t, d)
	defer stop()
	waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
	if err := d.restartSerialized(context.Background()); err != nil {
		t.Fatal(err)
	}
	calls, hosts, _ := platform.snapshot()
	hosts[0].mu.Lock()
	retires, stops := hosts[0].retires, hosts[0].stops
	hosts[0].mu.Unlock()
	if retires != 1 || stops != 0 || calls[len(calls)-1] != "restart" {
		t.Fatalf("retires=%d stops=%d calls=%q; want the host child retired, not stopped, before the restart", retires, stops, calls)
	}
}

// win-diff-1 W4: paperboatd's bounded stop of the host child must end before the Windows service manager's limit.
func TestPaperboatdStopFitsTheServiceManagerLimit(t *testing.T) {
	if own := hostStopLimit + 10*time.Second; own+5*time.Second > service.PaperboatdStopLimit {
		t.Fatalf("paperboatd stops in up to %s, but the service ends after %s", own, service.PaperboatdStopLimit)
	}
}

// G-08 (golden 2026-12-17): a container given a spent PAPERBOAT_ENROLLMENT_CREDENTIAL restarted its host child with
// the same token forever (1 s .. 30 s), so pb daemon --foreground neither served nor exited. A final refusal
// (EnrollmentRefusedExitCode) ends a container's supervision with a failure; elsewhere the credential is dropped
// and the next host child starts without it.
func TestPaperboatdStopsOfferingARefusedEnrollment(t *testing.T) {
	for _, container := range []bool{true, false} {
		platform := &fakePlatform{}
		d := testPaperboatd(t, platform)
		d.container = container
		d.enrollment = []byte(`{"enrollment_credential":"pbe_spent"}`)
		var stopped atomic.Bool
		d.stopRun = func() { stopped.Store(true) }
		var dropped atomic.Int32 // Windows deletes root\enrollment.json here, or every service start offers it again
		d.enrollmentConfirmed = func() { dropped.Add(1) }
		stop := supervise(t, d)
		waitFor(t, "the host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 1 })
		_, hosts, _ := platform.snapshot()
		hosts[0].code = EnrollmentRefusedExitCode
		hosts[0].exit()
		if container {
			waitFor(t, "the container's paperboatd to stop", stopped.Load)
			stop()
			if _, hosts, _ = platform.snapshot(); len(hosts) != 1 || d.exitCode.Load() != paperboatdExitConfig {
				t.Fatalf("container: %d host children, exit code %d; want 1 and %d", len(hosts), d.exitCode.Load(), paperboatdExitConfig)
			}
			continue
		}
		waitFor(t, "the next host child", func() bool { _, hosts, _ := platform.snapshot(); return len(hosts) == 2 })
		stop()
		platform.mu.Lock()
		enrollments := platform.enrollments
		platform.mu.Unlock()
		if stopped.Load() || enrollments[1] != nil || dropped.Load() != 1 {
			t.Fatalf("service: stopped %v, second offer %q, kept credential dropped %d times; want running, no credential, once",
				stopped.Load(), enrollments[1], dropped.Load())
		}
	}
}
