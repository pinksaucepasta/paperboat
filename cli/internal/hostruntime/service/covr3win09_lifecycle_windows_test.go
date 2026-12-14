//go:build windows

package service

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

func covR3win09Executable(t *testing.T, name string) string {
	t.Helper()
	if path, err := exec.LookPath(name); err == nil && path != "" {
		return path
	}
	if root := os.Getenv("SystemRoot"); root != "" {
		return filepath.Join(root, "System32", name)
	}
	t.Fatalf("locate %s: not found in PATH or SystemRoot", name)
	return ""
}

func covR3win09CreateProcess(t *testing.T, args []string) windows.Handle {
	t.Helper()
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		t.Fatal(err)
	}
	startup := &windows.StartupInfo{
		Cb:         uint32(unsafe.Sizeof(windows.StartupInfo{})),
		Flags:      windows.STARTF_USESHOWWINDOW,
		ShowWindow: windows.SW_HIDE,
	}
	var info windows.ProcessInformation
	flags := uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)
	if err := windows.CreateProcess(nil, commandLine, nil, nil, false, flags, nil, nil, startup, &info); err != nil {
		t.Fatalf("create %v: %v", args, err)
	}
	if err := windows.CloseHandle(info.Thread); err != nil {
		_ = windows.CloseHandle(info.Process)
		t.Fatalf("close thread: %v", err)
	}
	return info.Process
}

type covR3win09TestProcess struct {
	handle     windows.Handle
	consumed   bool
	finishOnce sync.Once
}

func (p *covR3win09TestProcess) covR3win09Finish() {
	p.finishOnce.Do(func() {
		if p.handle == 0 || p.consumed {
			return
		}
		_ = windows.TerminateProcess(p.handle, 1)
		_, _ = windows.WaitForSingleObject(p.handle, 2000)
		_ = windows.CloseHandle(p.handle)
	})
}

func covR3win09StartProcess(t *testing.T, args []string) *covR3win09TestProcess {
	t.Helper()
	proc := &covR3win09TestProcess{handle: covR3win09CreateProcess(t, args)}
	t.Cleanup(proc.covR3win09Finish)
	return proc
}

func covR3win09PipeOf(child *UserChild) io.ReadCloser {
	child.mu.Lock()
	defer child.mu.Unlock()
	return child.pipe
}

// covR3win09NamedPipePair is newSupervisorPipe without its SYSTEM-only DACL, its server end wrapped as
// StartUserChild wraps it: the lifecycle tests exercise readSupervisor, closePipe, Stop and Release on the
// handles, which need a connected named pipe but not the product pipe's LocalSystem-only creation (that creation
// is TestCovR3Win09NewSupervisorPipeConnectsAndRoundTrips, skipped unless SYSTEM).
func covR3win09NamedPipePair(t *testing.T) (io.ReadWriteCloser, windows.Handle) {
	t.Helper()
	name, err := supervisorPipeName()
	if err != nil {
		t.Fatal(err)
	}
	name16 := windows.StringToUTF16Ptr(name)
	server, err := windows.CreateNamedPipe(name16, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE|windows.FILE_FLAG_OVERLAPPED, windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 4096, 4096, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	client, err := windows.CreateFile(name16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, inheritableAttributes(), windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
	if err != nil {
		_ = windows.CloseHandle(server)
		t.Fatal(err)
	}
	if err := windows.ConnectNamedPipe(server, nil); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		_ = windows.CloseHandle(server)
		_ = windows.CloseHandle(client)
		t.Fatal(err)
	}
	pipe, err := winio.NewOpenFile(server)
	if err != nil {
		_ = windows.CloseHandle(server)
		_ = windows.CloseHandle(client)
		t.Fatal(err)
	}
	return pipe, client
}

type covR3win09OutputResult struct {
	data []byte
	err  error
}

func TestCovR3Win09ReadSupervisorClosesReadyOnlyOnReadyLine(t *testing.T) {
	server, childEnd := covR3win09NamedPipePair(t)
	child := &UserChild{pipe: server, ready: make(chan struct{})}
	childEndClosed := false
	t.Cleanup(func() {
		if !childEndClosed {
			_ = windows.CloseHandle(childEnd)
		}
		child.closePipe()
	})
	go child.readSupervisor()
	writeLine := func(line string) {
		t.Helper()
		var written uint32
		if err := windows.WriteFile(childEnd, []byte(line), &written, nil); err != nil {
			t.Fatalf("write %q: %v", line, err)
		}
	}
	writeLine("nope\n")
	select {
	case <-child.ready:
		t.Fatal("Ready closed on a non-ready line")
	case <-time.After(50 * time.Millisecond):
	}
	writeLine("ready\n")
	select {
	case <-child.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("Ready was not closed on the ready line")
	}
	// A second ready line must not panic (readyOnce guards the close).
	writeLine("ready\n")
	time.Sleep(50 * time.Millisecond)
	if err := windows.CloseHandle(childEnd); err != nil {
		t.Fatal(err)
	}
	childEndClosed = true
	child.closePipe()
}

func TestCovR3Win09WatchReportsChildExitCode(t *testing.T) {
	proc := covR3win09StartProcess(t, []string{covR3win09Executable(t, "cmd.exe"), "/d", "/c", "exit 7"})
	child := &UserChild{process: proc.handle, done: make(chan struct{})}
	if err := child.watch(); err != nil {
		t.Fatalf("watch: %v", err)
	}
	select {
	case <-child.done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not close Done for an exited child")
	}
	if code := child.ExitCode(); code != 7 {
		t.Fatalf("ExitCode = %d, want 7", code)
	}
	bad := &UserChild{process: windows.Handle(0x7fffffff), done: make(chan struct{})}
	if err := bad.watch(); err == nil {
		t.Fatal("watch on a bogus process handle succeeded")
	}
}

func TestCovR3Win09TerminateBranches(t *testing.T) {
	if err := (&UserChild{}).terminate(); err != nil {
		t.Fatalf("terminate with no job or process: %v, want nil", err)
	}
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	if err := (&UserChild{job: job}).terminate(); err != nil {
		_ = windows.CloseHandle(job)
		t.Fatalf("terminate empty job: %v, want nil", err)
	}
	if err := windows.CloseHandle(job); err != nil {
		t.Fatal(err)
	}
	// The job branch takes precedence: a bogus process handle is ignored.
	job2, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	jobChild := &UserChild{job: job2, process: windows.Handle(0x7fffffff)}
	if err := jobChild.terminate(); err != nil {
		_ = windows.CloseHandle(job2)
		t.Fatalf("terminate job with bogus process: %v, want nil from the job branch", err)
	}
	if err := windows.CloseHandle(job2); err != nil {
		t.Fatal(err)
	}
	// Without a job, a bogus process handle fails.
	bad := &UserChild{process: windows.Handle(0x7fffffff)}
	if err := bad.terminate(); err == nil {
		t.Fatal("terminate with a bogus process handle succeeded")
	}
}

func TestCovR3Win09ExitCodeBeforeAfterDoneAndOnWaitError(t *testing.T) {
	open := &UserChild{done: make(chan struct{}), code: 7}
	if got := open.ExitCode(); got != -1 {
		t.Fatalf("ExitCode before Done = %d, want -1", got)
	}
	close(open.done)
	if got := open.ExitCode(); got != 7 {
		t.Fatalf("ExitCode after Done = %d, want 7", got)
	}
	failed := &UserChild{done: make(chan struct{}), code: 7, waitErr: errCovR3win09Boom}
	close(failed.done)
	if got := failed.ExitCode(); got != -1 {
		t.Fatalf("ExitCode with waitErr = %d, want -1", got)
	}
}

func TestCovR3Win09OutputWithoutCaptureAndAfterEnd(t *testing.T) {
	bare := &UserChild{output: []byte("ignored")}
	if data, err := bare.Output(); data != nil || err != nil {
		t.Fatalf("Output without capture = %q, %v; want nil, nil", data, err)
	}
	child := &UserChild{done: make(chan struct{}), outputEnd: make(chan struct{})}
	results := make(chan covR3win09OutputResult, 1)
	go func() {
		data, err := child.Output()
		results <- covR3win09OutputResult{data: data, err: err}
	}()
	select {
	case got := <-results:
		t.Fatalf("Output returned before capture ended: %q, %v", got.data, got.err)
	case <-time.After(50 * time.Millisecond):
	}
	child.mu.Lock()
	child.output = []byte("captured")
	child.outputErr = errCovR3win09Boom
	child.mu.Unlock()
	close(child.done)
	close(child.outputEnd)
	select {
	case got := <-results:
		if string(got.data) != "captured" || !errors.Is(got.err, errCovR3win09Boom) {
			t.Fatalf("Output = %q, %v; want %q and errCovR3win09Boom", got.data, got.err, "captured")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Output did not return after Done and outputEnd closed")
	}
}

func TestCovR3Win09StopTerminatesUncooperativeChild(t *testing.T) {
	proc := covR3win09StartProcess(t, []string{covR3win09Executable(t, "ping.exe"), "-n", "60", "127.0.0.1"})
	server, childEnd := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd) }()
	child := &UserChild{process: proc.handle, done: make(chan struct{}), pipe: server}
	t.Cleanup(child.closePipe)
	if err := child.watch(); err != nil {
		t.Fatalf("watch: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := child.Stop(ctx); err != nil {
		t.Fatalf("Stop with cancelled context: %v", err)
	}
	// Stop closed the process handle through closeHandles.
	proc.consumed = true
	if got := covR3win09PipeOf(child); got != nil {
		t.Fatalf("pipe after Stop = %v, want nil", got)
	}
	if child.process != 0 {
		t.Fatalf("process after Stop = %#x, want 0", uintptr(child.process))
	}
	select {
	case <-child.done:
	default:
		t.Fatal("Done is not closed after Stop terminated the child")
	}
	if code := child.ExitCode(); code != 1 {
		t.Fatalf("ExitCode after terminate = %d, want 1", code)
	}

	// An already-exited child stops immediately.
	proc2 := covR3win09StartProcess(t, []string{covR3win09Executable(t, "cmd.exe"), "/d", "/c", "exit 0"})
	server2, childEnd2 := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd2) }()
	child2 := &UserChild{process: proc2.handle, done: make(chan struct{}), pipe: server2}
	t.Cleanup(child2.closePipe)
	if err := child2.watch(); err != nil {
		t.Fatalf("watch exited child: %v", err)
	}
	select {
	case <-child2.done:
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not close Done for the exited child")
	}
	started := time.Now()
	if err := child2.Stop(context.Background()); err != nil {
		t.Fatalf("Stop already-exited child: %v", err)
	}
	proc2.consumed = true
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("Stop on an exited child took %v, want an immediate return", elapsed)
	}
	if got := covR3win09PipeOf(child2); got != nil || child2.process != 0 {
		t.Fatalf("after Stop: pipe=%v process=%#x, want both zero", got, uintptr(child2.process))
	}
}

// covR3win09ClosePipeBounded runs closePipe under a hard bound so a deadlock there fails
// this test in seconds instead of consuming the whole package timeout.
func covR3win09ClosePipeBounded(t *testing.T, child *UserChild) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		child.closePipe()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closePipe blocked for 5s behind readSupervisor's pending read")
	}
}

func TestCovR3Win09ClosePipeZeroesAndUnblocksReader(t *testing.T) {
	// Disconnect phase, with no reader pending: closePipe zeroes the pipe, a second call is
	// safe, and a write on the still-open child end fails after the disconnect.
	server, childEnd := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd) }()
	child := &UserChild{pipe: server, ready: make(chan struct{})}
	covR3win09ClosePipeBounded(t, child)
	if got := covR3win09PipeOf(child); got != nil {
		t.Fatalf("pipe after closePipe = %v, want nil", got)
	}
	child.closePipe()
	if got := covR3win09PipeOf(child); got != nil {
		t.Fatalf("pipe after second closePipe = %v, want nil", got)
	}
	// Disconnecting the server means a write on the child end now fails.
	var written uint32
	if err := windows.WriteFile(childEnd, []byte("ready\n"), &written, nil); err == nil {
		t.Fatal("write to a disconnected supervisor pipe succeeded")
	}

	// Reader phase: readSupervisor has a read pending while the child end stays open and idle (a running child after
	// "ready"). closePipe must cancel that read rather than wait for it (on a synchronous handle it waited forever),
	// and the child end must then read EOF, which is how the child learns paperboatd went away.
	server2, childEnd2 := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd2) }()
	readerChild := &UserChild{pipe: server2, ready: make(chan struct{})}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readerChild.readSupervisor()
	}()
	var written2 uint32
	if err := windows.WriteFile(childEnd2, []byte("ready\n"), &written2, nil); err != nil {
		t.Fatalf("write ready line: %v", err)
	}
	select {
	case <-readerChild.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("Ready was not closed on the ready line")
	}
	time.Sleep(50 * time.Millisecond) // let readSupervisor block in its next read
	covR3win09ClosePipeBounded(t, readerChild)
	if got := covR3win09PipeOf(readerChild); got != nil {
		t.Fatalf("pipe after closePipe with reader = %v, want nil", got)
	}
	select {
	case <-readerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("readSupervisor did not return after closePipe")
	}
	buffer := make([]byte, 8)
	var readCount uint32
	if err := windows.ReadFile(childEnd2, buffer, &readCount, nil); !errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		t.Fatalf("child end read after closePipe: n=%d err=%v, want ERROR_BROKEN_PIPE (EOF)", readCount, err)
	}
}

func TestCovR3Win09CloseHandlesZeroesAndIsIdempotent(t *testing.T) {
	nul, err := openNul(windows.GENERIC_READ)
	if err != nil {
		t.Fatal(err)
	}
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	child := &UserChild{process: nul, job: job, profile: &loadedOwnerProfile{}}
	if err := child.closeHandles(); err != nil {
		t.Fatalf("closeHandles: %v", err)
	}
	if child.process != 0 || child.job != 0 || child.profile != nil {
		t.Fatalf("closeHandles left process=%#x job=%#x profile=%v", uintptr(child.process), uintptr(child.job), child.profile)
	}
	if err := child.closeHandles(); err != nil {
		t.Fatalf("second closeHandles: %v", err)
	}
	// An invalid process handle reports an error but still zeroes every field.
	job2, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	bad := &UserChild{process: windows.Handle(0x7fffffff), job: job2, profile: &loadedOwnerProfile{}}
	if err := bad.closeHandles(); err == nil {
		t.Fatal("closeHandles with a bogus process handle succeeded")
	}
	if bad.process != 0 || bad.job != 0 || bad.profile != nil {
		t.Fatalf("closeHandles on error left process=%#x job=%#x profile=%v", uintptr(bad.process), uintptr(bad.job), bad.profile)
	}
}

func TestCovR3Win09ReleaseRefusesJobChildAndReleasesBreakaway(t *testing.T) {
	nul, err := openNul(windows.GENERIC_READ)
	if err != nil {
		t.Fatal(err)
	}
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	server, childEnd := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd) }()
	refused := &UserChild{process: nul, job: job, pipe: server}
	err = refused.Release()
	if err == nil || !strings.Contains(err.Error(), "kill-on-close job") {
		t.Fatalf("Release job child err=%v, want an error naming the kill-on-close job", err)
	}
	if refused.process == 0 || refused.job == 0 || covR3win09PipeOf(refused) == nil {
		t.Fatalf("refused Release zeroed handles: process=%#x job=%#x pipe=%v", uintptr(refused.process), uintptr(refused.job), covR3win09PipeOf(refused))
	}
	covR3win09AssertHandleOpen(t, refused.process)
	// GetFileType rejects a job object handle; GetHandleInformation accepts any open handle.
	if _, err := covR3win09HandleFlags(refused.job); err != nil {
		t.Fatalf("job handle %#x should be open: %v", uintptr(refused.job), err)
	}
	covR3win09AssertHandleOpen(t, windows.Handle(covR3win09PipeOf(refused).(interface{ Fd() uintptr }).Fd()))
	refused.closePipe()
	if err := refused.closeHandles(); err != nil {
		t.Fatalf("cleanup closeHandles for refused child: %v", err)
	}

	// A breakaway child (no job) is released, not terminated.
	proc := covR3win09StartProcess(t, []string{covR3win09Executable(t, "ping.exe"), "-n", "60", "127.0.0.1"})
	server2, childEnd2 := covR3win09NamedPipePair(t)
	defer func() { _ = windows.CloseHandle(childEnd2) }()
	child := &UserChild{process: proc.handle, pipe: server2}
	var probe windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), proc.handle, windows.CurrentProcess(), &probe, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatalf("duplicate released process handle: %v", err)
	}
	defer func() { _ = windows.CloseHandle(probe) }()
	if err := child.Release(); err != nil {
		t.Fatalf("Release breakaway child: %v", err)
	}
	proc.consumed = true
	if child.process != 0 || covR3win09PipeOf(child) != nil {
		t.Fatalf("Release left process=%#x pipe=%v, want both zero", uintptr(child.process), covR3win09PipeOf(child))
	}
	result, err := windows.WaitForSingleObject(probe, 0)
	if err != nil || result != uint32(windows.WAIT_TIMEOUT) {
		t.Fatalf("released child wait result=%#x err=%v, want WAIT_TIMEOUT (still running)", result, err)
	}
}
