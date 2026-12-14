//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// covR3win11MakeJunction creates a directory junction (no elevation needed), as the hostinstall tests do.
func covR3win11MakeJunction(t *testing.T, link, target string) {
	t.Helper()
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J %s -> %s: %v %s", link, target, err, output)
	}
}

func covR3win11IsReparsePoint(path string) bool {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err == nil && attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

// RestoreUserDir puts a parked user\ tree back at user\ with its contents intact, the parked place gone, and
// treats a second call (nothing parked) as success.
func TestCovR3Win11RestoreUserDirPutsParkedTreeBack(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	p := &windowsPlatform{}
	if err := p.RestoreUserDir(); err != nil {
		t.Fatalf("RestoreUserDir with nothing parked: %v, want nil", err)
	}
	parkedUser := filepath.Join(statedir.RootDir(), "parked", "user")
	if err := os.MkdirAll(parkedUser, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parkedUser, "note.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := p.RestoreUserDir(); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(statedir.UserDir(), "note.txt")); err != nil || string(body) != "old" {
		t.Fatalf("restored user\\note.txt = %q (%v), want %q", body, err, "old")
	}
	if _, err := os.Lstat(parkedUser); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("parked\\user after the restore: err = %v, want it gone", err)
	}
	if err := p.RestoreUserDir(); err != nil {
		t.Fatalf("second RestoreUserDir (nothing parked): %v, want nil", err)
	}
	if body, err := os.ReadFile(filepath.Join(statedir.UserDir(), "note.txt")); err != nil || string(body) != "old" {
		t.Fatalf("user\\note.txt after the second restore = %q (%v), want it still %q", body, err, "old")
	}
}

// A junction or a plain file at root\parked\user is refused and left exactly where it is: nothing appears at
// user\ and the junction's target is untouched.
func TestCovR3Win11RestoreUserDirRefusesReparsePoint(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	p := &windowsPlatform{}
	parkedUser := filepath.Join(statedir.RootDir(), "parked", "user")
	if err := os.MkdirAll(filepath.Dir(parkedUser), 0o700); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	keep := filepath.Join(target, "keep.txt")
	if err := os.WriteFile(keep, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	covR3win11MakeJunction(t, parkedUser, target)

	err := p.RestoreUserDir()
	if err == nil {
		t.Fatal("RestoreUserDir restored a junction at parked\\user")
	}
	if !strings.Contains(err.Error(), "left in place") {
		t.Fatalf("RestoreUserDir on a junction = %v, want the left-in-place refusal", err)
	}
	if !covR3win11IsReparsePoint(parkedUser) {
		t.Fatal("the refused junction is no longer at parked\\user")
	}
	if body, err := os.ReadFile(keep); err != nil || string(body) != "keep" {
		t.Fatalf("the junction target after the refused restore = %q (%v), want %q", body, err, "keep")
	}
	if _, err := os.Lstat(statedir.UserDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user\\ after the refused restore: err = %v, want nothing there", err)
	}
	if err := os.Remove(parkedUser); err != nil {
		t.Fatal(err)
	}

	// A plain file in the parked place is likewise refused and left in place.
	if err := os.WriteFile(parkedUser, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	err = p.RestoreUserDir()
	if err == nil || !strings.Contains(err.Error(), "left in place") {
		t.Fatalf("RestoreUserDir on a plain file at parked\\user = %v, want the left-in-place refusal", err)
	}
	if body, err := os.ReadFile(parkedUser); err != nil || string(body) != "file" {
		t.Fatalf("the refused plain file = %q (%v), want it left as %q", body, err, "file")
	}
	if _, err := os.Lstat(statedir.UserDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("user\\ after the refused file restore: err = %v, want nothing there", err)
	}
}

// covR3win11FakeApplier records the modes Apply is asked for; with a gate set, Apply blocks until the gate
// closes so a serialization test can observe how many Applies run at once.
type covR3win11FakeApplier struct {
	mu                  sync.Mutex
	modes               []string
	applyErr            error
	closeErr            error
	closeCalls          int
	closeCtxHasDeadline bool
	active              int
	maxActive           int
	entered             chan struct{}
	gate                <-chan struct{}
	order               *covR3win11Order
}

func (a *covR3win11FakeApplier) Apply(_ context.Context, mode string) error {
	a.mu.Lock()
	a.active++
	if a.active > a.maxActive {
		a.maxActive = a.active
	}
	a.mu.Unlock()
	if a.entered != nil {
		a.entered <- struct{}{}
	}
	if a.gate != nil {
		<-a.gate
	}
	a.mu.Lock()
	a.modes = append(a.modes, mode)
	a.active--
	err := a.applyErr
	a.mu.Unlock()
	return err
}

func (a *covR3win11FakeApplier) Close(ctx context.Context) error {
	a.mu.Lock()
	a.closeCalls++
	if ctx != nil {
		_, a.closeCtxHasDeadline = ctx.Deadline()
	}
	err := a.closeErr
	a.mu.Unlock()
	if a.order != nil {
		a.order.covR3win11Add("close")
	}
	return err
}

func (a *covR3win11FakeApplier) covR3win11SetApplyErr(err error) {
	a.mu.Lock()
	a.applyErr = err
	a.mu.Unlock()
}

func (a *covR3win11FakeApplier) covR3win11Modes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.modes...)
}

func (a *covR3win11FakeApplier) covR3win11MaxActive() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.maxActive
}

func (a *covR3win11FakeApplier) covR3win11CloseCalls() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closeCalls
}

func (a *covR3win11FakeApplier) covR3win11CloseCtxHasDeadline() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closeCtxHasDeadline
}

// covR3win11Order is a mutex-guarded event log shared by the fake applier and the fake process exit.
type covR3win11Order struct {
	mu     sync.Mutex
	events []string
}

func (o *covR3win11Order) covR3win11Add(event string) {
	o.mu.Lock()
	o.events = append(o.events, event)
	o.mu.Unlock()
}

func (o *covR3win11Order) covR3win11Snapshot() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.events...)
}

// KeepAwake maps on to the keep-awake mode and off to allow-sleep, and an Apply failure reaches the caller.
func TestCovR3Win11KeepAwakeMapsOnOffAndPropagatesError(t *testing.T) {
	sentinel := errors.New("covr3win11 apply sentinel")
	fake := &covR3win11FakeApplier{}
	p := &windowsPlatform{keepAwake: fake}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := p.KeepAwake(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := p.KeepAwake(ctx, false); err != nil {
		t.Fatal(err)
	}
	modes := fake.covR3win11Modes()
	if len(modes) != 2 || modes[0] != hostservice.KeepAwake || modes[1] != hostservice.AllowSleep {
		t.Fatalf("applier modes = %q, want [%q %q] for on then off", modes, hostservice.KeepAwake, hostservice.AllowSleep)
	}

	fake.covR3win11SetApplyErr(sentinel)
	if err := p.KeepAwake(ctx, true); !errors.Is(err, sentinel) {
		t.Fatalf("KeepAwake with a failing applier = %v, want the sentinel", err)
	}
	modes = fake.covR3win11Modes()
	if len(modes) != 3 || modes[2] != hostservice.KeepAwake {
		t.Fatalf("applier modes after the failed call = %q, want the keep-awake attempt recorded third", modes)
	}
}

// Concurrent KeepAwake calls are serialized by the platform mutex: while one Apply is blocked inside the
// applier, no other call enters it.
func TestCovR3Win11KeepAwakeSerializesConcurrentApplies(t *testing.T) {
	gate := make(chan struct{})
	fake := &covR3win11FakeApplier{entered: make(chan struct{}, 8), gate: gate}
	p := &windowsPlatform{keepAwake: fake}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := range 4 {
		wg.Add(1)
		go func(on bool) {
			defer wg.Done()
			errs <- p.KeepAwake(ctx, on)
		}(i%2 == 0)
	}
	select {
	case <-fake.entered:
	case <-time.After(2 * time.Second):
		close(gate)
		wg.Wait()
		t.Fatal("no Apply entered within 2s")
	}
	// Bounded chance for any incorrectly concurrent caller to enter while the first Apply is blocked.
	time.Sleep(50 * time.Millisecond)
	enteredWhileBlocked := len(fake.entered)
	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent KeepAwake: %v", err)
		}
	}
	if enteredWhileBlocked != 0 {
		t.Fatalf("%d extra Applies entered while the first was blocked, want serialization", enteredWhileBlocked)
	}
	if max := fake.covR3win11MaxActive(); max != 1 {
		t.Fatalf("max concurrent Applies = %d, want 1", max)
	}
	modes := fake.covR3win11Modes()
	keepAwake, allowSleep := 0, 0
	for _, mode := range modes {
		switch mode {
		case hostservice.KeepAwake:
			keepAwake++
		case hostservice.AllowSleep:
			allowSleep++
		default:
			t.Fatalf("unexpected mode %q", mode)
		}
	}
	if len(modes) != 4 || keepAwake != 2 || allowSleep != 2 {
		t.Fatalf("modes = %q, want two %q and two %q", modes, hostservice.KeepAwake, hostservice.AllowSleep)
	}
}

// Restart closes the keep-awake applier under a bounded context before exiting with the service-restart code,
// and a Close failure does not stop the exit or surface as Restart's error.
func TestCovR3Win11RestartClosesKeepAwakeThenExits3(t *testing.T) {
	order := &covR3win11Order{}
	sentinel := errors.New("covr3win11 close sentinel")
	fake := &covR3win11FakeApplier{closeErr: sentinel, order: order}
	previous, previousSSHD := exitProcess, restartSSHD
	exitCode := -1
	exitProcess = func(code int) {
		exitCode = code
		order.covR3win11Add("exit")
	}
	restartSSHD = func(context.Context) error { order.covR3win11Add("sshd"); return nil } // never the real SCM
	t.Cleanup(func() { exitProcess, restartSSHD = previous, previousSSHD })

	p := &windowsPlatform{keepAwake: fake}
	// No deadline of its own: only Restart's bounded Close context can give Close a deadline.
	ctx := context.Background()
	if err := p.Restart(ctx); err != nil {
		t.Fatalf("Restart with a failing Close = %v, want nil (the Close error is discarded)", err)
	}
	if exitCode != 3 {
		t.Fatalf("exit code = %d, want 3 (the service manager's restart recovery)", exitCode)
	}
	if exitCode != windowsRestartExitCode {
		t.Fatalf("exit code = %d, want windowsRestartExitCode = %d", exitCode, windowsRestartExitCode)
	}
	if events := order.covR3win11Snapshot(); len(events) != 3 || events[0] != "sshd" || events[1] != "close" || events[2] != "exit" {
		t.Fatalf("event order = %v, want [sshd close exit]", events)
	}
	if calls := fake.covR3win11CloseCalls(); calls != 1 {
		t.Fatalf("applier Close ran %d times, want 1", calls)
	}
	if !fake.covR3win11CloseCtxHasDeadline() {
		t.Fatal("the context Close received has no deadline, want Restart's bounded (5s) context")
	}
}
