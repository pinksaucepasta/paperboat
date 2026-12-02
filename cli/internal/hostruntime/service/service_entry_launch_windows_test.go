//go:build windows

package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

func TestEnrolledProcessLaunchIsSilentAndSuspended(t *testing.T) {
	want := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED | windows.EXTENDED_STARTUPINFO_PRESENT)
	if got := enrolledProcessCreationFlags(); got != want {
		t.Fatalf("creation flags=%#x want=%#x", got, want)
	}
	startup := enrolledProcessStartupInfo()
	if startup.Flags&windows.STARTF_USESHOWWINDOW == 0 || startup.ShowWindow != windows.SW_HIDE {
		t.Fatalf("startup does not hide the enrolled process: %+v", startup)
	}
}

func TestEnrolledProcessOwnsUsablePrivateStandardHandles(t *testing.T) {
	startup, stopInput, closeStartup, err := enrolledProcessStartupWithStdio("", false)
	if stopInput != 0 {
		t.Fatal("a stop input without a stop pipe")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer closeStartup()
	if startup.Flags&windows.STARTF_USESTDHANDLES == 0 || startup.ProcThreadAttributeList == nil {
		t.Fatal("standard handles lack an explicit inheritance list")
	}
	var written uint32
	for _, handle := range []windows.Handle{startup.StdOutput, startup.StdErr} {
		if err := windows.WriteFile(handle, []byte("private-probe"), &written, nil); err != nil {
			t.Fatal(err)
		}
	}
	handles := []windows.Handle{startup.StdInput, startup.StdOutput, startup.StdErr}
	closeStartup()
	for _, handle := range handles {
		if _, err := windows.GetFileType(handle); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatal("owned standard handle remained open")
		}
	}
}

// G-09: an SCM stop closes the workload's stop input, which its stdin reads as the end of input (hostd then
// shuts down and sends its offline goodbye); the service's end is never inherited by the workload.
func TestEnrolledProcessStopInputEndsTheWorkloadsStdin(t *testing.T) {
	startup, stopInput, closeStartup, err := enrolledProcessStartupWithStdio("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStartup()
	if stopInput == 0 {
		t.Fatal("no stop input")
	}
	var flags uint32
	if err := getHandleInformation(stopInput, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Fatalf("stop input inheritable: flags=%#x err=%v", flags, err)
	}
	if err := getHandleInformation(startup.StdInput, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT == 0 {
		t.Fatalf("workload stdin not inheritable: flags=%#x err=%v", flags, err)
	}
	process := &enrolledProcess{stopInput: stopInput}
	if !process.requestStop() || process.requestStop() {
		t.Fatal("requestStop must close the stop input exactly once")
	}
	var buffer [1]byte
	var read uint32
	if err := windows.ReadFile(startup.StdInput, buffer[:], &read, nil); !errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		t.Fatalf("workload stdin after the stop request: read=%d err=%v, want end of input", read, err)
	}
}

func TestAwaitWorkloadExitReturnsOnExitOrGrace(t *testing.T) {
	statuses := make(chan svc.Status, 16)
	done := make(chan workloadExit, 1)
	done <- workloadExit{}
	started := time.Now()
	awaitWorkloadExit(done, statuses, time.Minute)
	if time.Since(started) > 5*time.Second {
		t.Fatal("did not return when the workload exited")
	}
	if status := <-statuses; status.State != svc.StopPending {
		t.Fatalf("status=%v, want StopPending first", status.State)
	}
	started = time.Now()
	awaitWorkloadExit(make(chan workloadExit), statuses, 200*time.Millisecond)
	if elapsed := time.Since(started); elapsed < 200*time.Millisecond || elapsed > 5*time.Second {
		t.Fatalf("grace not honoured: %v", elapsed)
	}
}

// hostd's owner mode switch (pb service stop/start) is relaunched in place, never an SCM failure (7031/7024);
// failures, interrupted workloads and a restart request right after launch are not.
func TestRestartRequestedOnlyForTheRestartCode(t *testing.T) {
	ran := workloadRestartFloor
	for _, tc := range []struct {
		exit        workloadExit
		interrupted bool
		ran         time.Duration
		want        bool
	}{
		{workloadExit{code: WorkloadRestartExitCode}, false, ran, true},
		{workloadExit{code: 1}, false, ran, false},
		{workloadExit{code: 0}, false, ran, false},
		{workloadExit{code: WorkloadRestartExitCode, err: windows.ERROR_INVALID_HANDLE}, false, ran, false},
		{workloadExit{code: WorkloadRestartExitCode}, true, ran, false},
		{workloadExit{code: WorkloadRestartExitCode}, false, time.Second, false},
	} {
		if got := restartRequested(tc.exit, tc.interrupted, tc.ran); got != tc.want {
			t.Errorf("restartRequested(%+v, %v, %v) = %v, want %v", tc.exit, tc.interrupted, tc.ran, got, tc.want)
		}
	}
}

func TestEnrolledProcessOutputGoesToItsServiceLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", serviceLogLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	startup, _, closeStartup, err := enrolledProcessStartupWithStdio(log, false)
	if err != nil {
		t.Fatal(err)
	}
	var written uint32
	for _, line := range []string{"stdout-line\n", "stderr-line\n"} {
		handle := startup.StdOutput
		if strings.HasPrefix(line, "stderr") {
			handle = startup.StdErr
		}
		if err := windows.WriteFile(handle, []byte(line), &written, nil); err != nil {
			t.Fatal(err)
		}
	}
	closeStartup()
	got, err := os.ReadFile(log)
	if err != nil || string(got) != "stdout-line\nstderr-line\n" {
		t.Fatalf("service log = %q, %v; want both streams, the oversized log started over", got, err)
	}
}

func TestNewServiceLogIsProtected(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	handle, err := openServiceLog(log)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(handle)
	if !windowssecurity.ProtectedDACLMatches(log, serviceLogSecurity) {
		t.Fatal("a new service log must be readable by SYSTEM and Administrators only")
	}
}

var procGetHandleInformation = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")

func getHandleInformation(handle windows.Handle, flags *uint32) error {
	if result, _, err := procGetHandleInformation.Call(uintptr(handle), uintptr(unsafe.Pointer(flags))); result == 0 {
		return err
	}
	return nil
}
