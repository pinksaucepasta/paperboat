//go:build windows

package elevation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func covR3win18TempExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "paperboat.exe")
	if err := os.WriteFile(path, []byte("MZ covr3win18"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type covR3win18Launcher struct {
	mu         sync.Mutex
	calls      int
	executable string
	parameters string
	directory  string
	handle     windows.Handle
	err        error
	release    <-chan struct{}
	started    chan struct{}
}

func (r *covR3win18Launcher) setResult(handle windows.Handle, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handle, r.err = handle, err
}

func (r *covR3win18Launcher) launch(executable, parameters, directory string) (windows.Handle, error) {
	r.mu.Lock()
	r.calls++
	r.executable, r.parameters, r.directory = executable, parameters, directory
	handle, err, release, started := r.handle, r.err, r.release, r.started
	r.mu.Unlock()
	if started != nil {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	if release != nil {
		<-release
	}
	return handle, err
}

func (r *covR3win18Launcher) snapshot() (int, string, string, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.executable, r.parameters, r.directory
}

// Deleting the nil-context guard (bridge_windows.go:129) or mapping pin
// failures to Protocol instead of Unavailable (:134) fails these assertions,
// and a launched fake would make the call count nonzero.
func TestCovR3Win18LaunchDetachedRefusesNilContextAndInvalidExecutable(t *testing.T) {
	source := covR3win18TempExecutable(t)
	notExe := filepath.Join(t.TempDir(), "paperboat.txt")
	if err := os.WriteFile(notExe, []byte("MZ covr3win18"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing.exe")

	bridgeTestMutex.Lock()
	defer bridgeTestMutex.Unlock()
	previous, previousElevated := shellExecuteExForRun, isCurrentProcessElevatedForRun
	defer func() { shellExecuteExForRun, isCurrentProcessElevatedForRun = previous, previousElevated }()
	recorder := &covR3win18Launcher{}
	recorder.setResult(0, windows.ERROR_CANCELLED)
	shellExecuteExForRun = recorder.launch
	isCurrentProcessElevatedForRun = func() bool { return false }

	//lint:ignore SA1012 This test verifies that a nil context is refused.
	if err := LaunchDetached(nil, source, []string{"x"}); !errors.Is(err, ErrElevationProtocol) {
		t.Fatalf("nil context error = %v, want ErrElevationProtocol", err)
	}
	if calls, _, _, _ := recorder.snapshot(); calls != 0 {
		t.Fatalf("launcher called %d times for a nil context, want 0", calls)
	}
	for _, tc := range []struct {
		name       string
		executable string
	}{
		{"non-exe", notExe},
		{"missing exe", missing},
		{"empty path", ""},
	} {
		err := LaunchDetached(context.Background(), tc.executable, nil)
		if !errors.Is(err, ErrElevationUnavailable) {
			t.Fatalf("%s error = %v, want ErrElevationUnavailable", tc.name, err)
		}
		if calls, _, _, _ := recorder.snapshot(); calls != 0 {
			t.Fatalf("%s: launcher called %d times, want 0", tc.name, calls)
		}
	}
}

// Removing the launch-error mapping (:160-162), the zero-handle refusal
// (:163-165), or quoteWindowsArgument joining (:137-147) fails a phase here.
func TestCovR3Win18LaunchDetachedMapsLauncherErrorsAndQuotesArguments(t *testing.T) {
	source := covR3win18TempExecutable(t)

	bridgeTestMutex.Lock()
	defer bridgeTestMutex.Unlock()
	previous, previousElevated := shellExecuteExForRun, isCurrentProcessElevatedForRun
	defer func() { shellExecuteExForRun, isCurrentProcessElevatedForRun = previous, previousElevated }()
	recorder := &covR3win18Launcher{}
	shellExecuteExForRun = recorder.launch
	isCurrentProcessElevatedForRun = func() bool { return false }

	recorder.setResult(0, windows.ERROR_CANCELLED)
	if err := LaunchDetached(context.Background(), source, nil); !errors.Is(err, ErrElevationDenied) || errors.Is(err, ErrElevationUnavailable) {
		t.Fatalf("ERROR_CANCELLED error = %v, want ErrElevationDenied only", err)
	}

	recorder.setResult(0, nil)
	if err := LaunchDetached(context.Background(), source, nil); !errors.Is(err, ErrElevationUnavailable) {
		t.Fatalf("zero handle error = %v, want ErrElevationUnavailable", err)
	}

	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// A successful LaunchDetached closes this handle itself (:166).
	recorder.setResult(event, nil)
	args := []string{"plain", "a b", `say "hi"`, "", `C:\dir\`}
	if err := LaunchDetached(context.Background(), source, args); err != nil {
		t.Fatalf("valid launch error = %v, want nil", err)
	}
	calls, executable, parameters, directory := recorder.snapshot()
	if calls != 3 {
		t.Fatalf("launcher calls = %d, want 3", calls)
	}
	if executable != source {
		t.Fatalf("launcher executable = %q, want %q", executable, source)
	}
	if directory != filepath.Dir(source) {
		t.Fatalf("launcher directory = %q, want %q", directory, filepath.Dir(source))
	}
	if want := `plain "a b" "say \"hi\"" "" C:\dir\`; parameters != want {
		t.Fatalf("launcher parameters = %q, want %q", parameters, want)
	}
}

type covR3win18TerminateRecord struct {
	handle windows.Handle
	code   uint32
}

// Removing the ctx.Done branch or its stopProcess goroutine (:153-158) either
// blocks past cancellation or never records the late handle termination.
func TestCovR3Win18LaunchDetachedCancelTerminatesLateLaunch(t *testing.T) {
	source := covR3win18TempExecutable(t)
	event, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The fake terminate seam does not terminate or close this handle.
	defer windows.CloseHandle(event)

	bridgeTestMutex.Lock()
	defer bridgeTestMutex.Unlock()
	previous, previousElevated, previousTerminate := shellExecuteExForRun, isCurrentProcessElevatedForRun, terminateProcess
	defer func() {
		shellExecuteExForRun, isCurrentProcessElevatedForRun, terminateProcess = previous, previousElevated, previousTerminate
	}()
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	terminated := make(chan covR3win18TerminateRecord, 1)
	recorder := &covR3win18Launcher{handle: event, release: release, started: started}
	shellExecuteExForRun = recorder.launch
	isCurrentProcessElevatedForRun = func() bool { return false }
	terminateProcess = func(handle windows.Handle, code uint32) error {
		terminated <- covR3win18TerminateRecord{handle: handle, code: code}
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- LaunchDetached(ctx, source, []string{"--uninstall"}) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("launcher did not start")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrElevationCanceled) {
			t.Fatalf("canceled launch error = %v, want ErrElevationCanceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("LaunchDetached did not return on cancellation while the launcher was still blocked")
	}

	releaseOnce.Do(func() { close(release) })
	select {
	case got := <-terminated:
		if got.handle != event {
			t.Fatalf("terminated handle = %#x, want late launch handle %#x", got.handle, event)
		}
		if got.code != bridgeShutdownCode {
			t.Fatalf("termination code = %#x, want bridgeShutdownCode %#x", got.code, bridgeShutdownCode)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("late launch handle was not terminated after cancellation")
	}
}

// Removing TrimSpace or the message == base.Error() guard (:461-467) adds an
// empty or duplicated suffix, failing the exact-text and bare-identity checks.
func TestCovR3Win18ResultContextErrorBareAndAnnotated(t *testing.T) {
	for _, tc := range []struct {
		name     string
		base     error
		message  string
		wantText string
		wantBare bool
	}{
		{"empty", ErrElevationCanceled, "", ErrElevationCanceled.Error(), true},
		{"whitespace", ErrElevationCanceled, "  \t ", ErrElevationCanceled.Error(), true},
		{"same message", ErrElevationCanceled, ErrElevationCanceled.Error(), ErrElevationCanceled.Error(), true},
		{"same message padded", ErrElevationTimedOut, "  " + ErrElevationTimedOut.Error() + "  ", ErrElevationTimedOut.Error(), true},
		{"distinct", ErrElevationCanceled, "install step stopped", ErrElevationCanceled.Error() + ": install step stopped", false},
		{"distinct padded timed out", ErrElevationTimedOut, "  readiness timed out  ", ErrElevationTimedOut.Error() + ": readiness timed out", false},
	} {
		err := resultContextError(tc.base, tc.message)
		if !errors.Is(err, tc.base) {
			t.Errorf("%s: errors.Is(%v, %v) = false", tc.name, err, tc.base)
		}
		if err.Error() != tc.wantText {
			t.Errorf("%s: error text = %q, want %q", tc.name, err.Error(), tc.wantText)
		}
		if tc.wantBare && err != tc.base {
			t.Errorf("%s: error = %v, want the bare base sentinel", tc.name, err)
		}
		if !tc.wantBare && err == tc.base {
			t.Errorf("%s: distinct message returned the bare base sentinel", tc.name)
		}
	}
}

var errCovR3win18Wait = errors.New("covr3win18 wait failed")

type covR3win18StopRecorder struct {
	terminateCalls  int
	terminateHandle windows.Handle
	terminateCode   uint32
	waitCalls       int
	waitHandle      windows.Handle
	waitHasDeadline bool
	waitRemaining   time.Duration
	waitErr         error
}

// Removing the zero-handle shortcut (:1602-1604), the bounded wait context
// (:1606), or propagating the wait error (:1608) fails a phase below.
func TestCovR3Win18StopProcessAndWait(t *testing.T) {
	bridgeTestMutex.Lock()
	defer bridgeTestMutex.Unlock()
	previousTerminate, previousWait := terminateProcess, waitForProcess
	defer func() { terminateProcess, waitForProcess = previousTerminate, previousWait }()

	recorder := &covR3win18StopRecorder{}
	terminateProcess = func(handle windows.Handle, code uint32) error {
		recorder.terminateCalls++
		recorder.terminateHandle, recorder.terminateCode = handle, code
		return nil
	}
	waitForProcess = func(ctx context.Context, handle windows.Handle) error {
		recorder.waitCalls++
		recorder.waitHandle = handle
		deadline, ok := ctx.Deadline()
		recorder.waitHasDeadline = ok
		if ok {
			recorder.waitRemaining = time.Until(deadline)
		}
		return recorder.waitErr
	}

	if err := stopProcessAndWait(0); err != nil {
		t.Fatalf("zero handle error = %v, want nil", err)
	}
	if recorder.terminateCalls != 0 || recorder.waitCalls != 0 {
		t.Fatalf("zero handle: terminate calls = %d, wait calls = %d, want 0/0", recorder.terminateCalls, recorder.waitCalls)
	}

	const fakeHandle = windows.Handle(0x1234)
	if err := stopProcessAndWait(fakeHandle); err != nil {
		t.Fatalf("waited handle error = %v, want nil", err)
	}
	if recorder.terminateCalls != 1 || recorder.terminateHandle != fakeHandle || recorder.terminateCode != bridgeShutdownCode {
		t.Fatalf("terminate = %d calls handle %#x code %#x, want 1 call %#x %#x",
			recorder.terminateCalls, recorder.terminateHandle, recorder.terminateCode, fakeHandle, bridgeShutdownCode)
	}
	if recorder.waitCalls != 1 || recorder.waitHandle != fakeHandle {
		t.Fatalf("wait = %d calls handle %#x, want 1 call %#x", recorder.waitCalls, recorder.waitHandle, fakeHandle)
	}
	if !recorder.waitHasDeadline || recorder.waitRemaining <= 1500*time.Millisecond || recorder.waitRemaining > bridgeCancelGrace {
		t.Fatalf("wait deadline present=%v remaining=%s, want a deadline within bridgeCancelGrace (%s)",
			recorder.waitHasDeadline, recorder.waitRemaining, bridgeCancelGrace)
	}

	recorder.terminateCalls, recorder.waitCalls = 0, 0
	recorder.waitErr = errCovR3win18Wait
	if err := stopProcessAndWait(fakeHandle); !errors.Is(err, errCovR3win18Wait) {
		t.Fatalf("failed wait error = %v, want the wait error propagated", err)
	}
	if recorder.terminateCalls != 1 || recorder.waitCalls != 1 {
		t.Fatalf("failed wait: terminate calls = %d, wait calls = %d, want 1/1", recorder.terminateCalls, recorder.waitCalls)
	}
}
