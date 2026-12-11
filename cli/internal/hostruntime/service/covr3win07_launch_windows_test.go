//go:build windows

package service

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func covR3win07Executable(t *testing.T, name string) string {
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

var covR3win07ProcIsProcessInJob = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")

func covR3win07CurrentProcessInJob() bool {
	var inJob int32
	status, _, _ := covR3win07ProcIsProcessInJob.Call(uintptr(windows.CurrentProcess()), 0, uintptr(unsafe.Pointer(&inJob)))
	return status != 0 && inJob != 0
}

func covR3win07CreateProcess(t *testing.T, args []string, inherit bool, flags uint32, startup *windows.StartupInfo) windows.ProcessInformation {
	t.Helper()
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(args))
	if err != nil {
		t.Fatal(err)
	}
	if startup == nil {
		startup = &windows.StartupInfo{
			Cb:         uint32(unsafe.Sizeof(windows.StartupInfo{})),
			Flags:      windows.STARTF_USESHOWWINDOW,
			ShowWindow: windows.SW_HIDE,
		}
	}
	flags |= uint32(windows.CREATE_NO_WINDOW | windows.CREATE_NEW_PROCESS_GROUP)
	var info windows.ProcessInformation
	if err := windows.CreateProcess(nil, commandLine, nil, nil, inherit, flags, nil, nil, startup, &info); err != nil {
		t.Fatalf("create %v: %v", args, err)
	}
	return info
}

func covR3win07StartPingAssigned(t *testing.T, job windows.Handle, startup *windows.StartupInfo, inherit bool, extraFlags uint32) windows.ProcessInformation {
	t.Helper()
	ping := covR3win07Executable(t, "ping.exe")
	info := covR3win07CreateProcess(t, []string{ping, "-n", "60", "127.0.0.1"}, inherit, windows.CREATE_SUSPENDED|extraFlags, startup)
	cleanup := func() {
		_ = windows.TerminateProcess(info.Process, 1)
		_ = windows.Close(info.Thread)
		_ = windows.Close(info.Process)
	}
	if job != 0 {
		if err := windows.AssignProcessToJobObject(job, info.Process); err != nil {
			cleanup()
			t.Fatalf("assign ping to job: %v", err)
		}
	}
	if _, err := windows.ResumeThread(info.Thread); err != nil {
		cleanup()
		t.Fatalf("resume ping: %v", err)
	}
	if err := windows.Close(info.Thread); err != nil {
		cleanup()
		t.Fatalf("close ping thread: %v", err)
	}
	info.Thread = 0
	return info
}

func covR3win07DuplicateWaitHandle(t *testing.T, handle windows.Handle) windows.Handle {
	t.Helper()
	var dup windows.Handle
	if err := windows.DuplicateHandle(windows.CurrentProcess(), handle, windows.CurrentProcess(), &dup, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatalf("duplicate process handle: %v", err)
	}
	return dup
}

func covR3win07AssertExited(t *testing.T, handle windows.Handle, timeout time.Duration) uint32 {
	t.Helper()
	result, err := windows.WaitForSingleObject(handle, uint32(timeout/time.Millisecond))
	if err != nil {
		t.Fatalf("wait for process exit: %v", err)
	}
	if result != windows.WAIT_OBJECT_0 {
		t.Fatalf("process did not exit within %v (wait result %#x)", timeout, result)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(handle, &code); err != nil {
		t.Fatalf("get exit code: %v", err)
	}
	if code == 259 { // STILL_ACTIVE
		t.Fatalf("process exit code still STILL_ACTIVE after wait")
	}
	return code
}

func covR3win07AssertHandleInvalid(t *testing.T, handle windows.Handle, what string) {
	t.Helper()
	if _, err := windows.GetFileType(handle); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("%s handle %#x: GetFileType err=%v, want ERROR_INVALID_HANDLE", what, uintptr(handle), err)
	}
}

func TestCovR3Win07WatchWorkloadReportsExitCode(t *testing.T) {
	cmdExe := covR3win07Executable(t, "cmd.exe")
	info := covR3win07CreateProcess(t, []string{cmdExe, "/c", "exit", "7"}, false, 0, nil)
	if err := windows.Close(info.Thread); err != nil {
		_ = windows.Close(info.Process)
		t.Fatalf("close thread: %v", err)
	}
	defer windows.Close(info.Process)
	done, err := watchWorkload(&enrolledProcess{process: info.Process})
	if err != nil {
		t.Fatal(err)
	}
	if done == nil {
		t.Fatal("watchWorkload returned a nil channel")
	}
	select {
	case exit := <-done:
		if exit.err != nil {
			t.Fatalf("workload exit err=%v, want nil", exit.err)
		}
		if exit.code != 7 {
			t.Fatalf("workload exit code=%d, want 7", exit.code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watchWorkload did not report the exit")
	}
}

func TestCovR3Win07WatchWorkloadBogusHandle(t *testing.T) {
	done, err := watchWorkload(&enrolledProcess{process: windows.Handle(0x7fffffff)})
	if err == nil {
		t.Fatal("bogus process handle was accepted")
	}
	if done != nil {
		t.Fatal("bogus process handle returned a channel")
	}
}

func TestCovR3Win07EnrolledProcessCloseTerminatesJobAndIsIdempotent(t *testing.T) {
	startup, stopInput, closeStartup, err := enrolledProcessStartupWithStdio("", true)
	if err != nil {
		t.Fatal(err)
	}
	defer closeStartup()
	if stopInput == 0 {
		t.Fatal("no stop input")
	}
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	jobClosed := false
	defer func() {
		if !jobClosed {
			_ = windows.Close(job)
		}
	}()
	info := covR3win07StartPingAssigned(t, job, &startup.StartupInfo, true, windows.EXTENDED_STARTUPINFO_PRESENT)
	waitHandle := covR3win07DuplicateWaitHandle(t, info.Process)
	defer windows.Close(waitHandle)
	processHandle := info.Process
	jobHandle := job
	proc := &enrolledProcess{process: info.Process, job: job, stopInput: stopInput}
	defer func() { _ = proc.Close() }()
	if err := proc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	jobClosed = true
	if proc.process != 0 || proc.job != 0 || proc.stopInput != 0 {
		t.Fatalf("Close left handles open: process=%#x job=%#x stopInput=%#x", uintptr(proc.process), uintptr(proc.job), uintptr(proc.stopInput))
	}
	if !proc.jobTerminationRequested {
		t.Fatal("Close did not record job termination")
	}
	covR3win07AssertExited(t, waitHandle, 5*time.Second)
	covR3win07AssertHandleInvalid(t, processHandle, "process")
	covR3win07AssertHandleInvalid(t, jobHandle, "job")
	var buffer [1]byte
	var read uint32
	if err := windows.ReadFile(startup.StdInput, buffer[:], &read, nil); !errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		t.Fatalf("workload stdin after Close: read=%d err=%v, want end of input", read, err)
	}
	if err := proc.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := (&enrolledProcess{}).Close(); err != nil {
		t.Fatalf("zero-value Close: %v", err)
	}
}

func TestCovR3Win07EnrolledProcessCloseJobTerminatesOnce(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	jobClosed := false
	defer func() {
		if !jobClosed {
			_ = windows.Close(job)
		}
	}()
	info := covR3win07StartPingAssigned(t, job, nil, false, 0)
	defer windows.Close(info.Process)
	proc := &enrolledProcess{job: job}
	if err := proc.closeJob(); err != nil {
		t.Fatalf("closeJob: %v", err)
	}
	if !proc.jobTerminationRequested {
		t.Fatal("closeJob did not set jobTerminationRequested")
	}
	if code := covR3win07AssertExited(t, info.Process, 5*time.Second); code != 1 {
		t.Fatalf("exit code=%d, want 1 from TerminateJobObject", code)
	}
	if err := proc.closeJob(); err != nil {
		t.Fatalf("second closeJob: %v", err)
	}
	if err := windows.Close(job); err != nil {
		t.Fatal(err)
	}
	jobClosed = true
	if err := (&enrolledProcess{}).closeJob(); err != nil {
		t.Fatalf("closeJob with no job: %v", err)
	}
}

func TestCovR3Win07WaitWindowsJobEmpty(t *testing.T) {
	emptyJob, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.Close(emptyJob)
	started := time.Now()
	if err := waitWindowsJobEmpty(emptyJob, 5*time.Second); err != nil {
		t.Fatalf("empty job: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("empty job took %v, want immediate", elapsed)
	}

	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.Close(job)
	info := covR3win07StartPingAssigned(t, job, nil, false, 0)
	defer windows.Close(info.Process)
	started = time.Now()
	err = waitWindowsJobEmpty(job, 50*time.Millisecond)
	if !errors.Is(err, windows.ERROR_TIMEOUT) {
		t.Fatalf("busy job err=%v, want ERROR_TIMEOUT", err)
	}
	if elapsed := time.Since(started); elapsed < 40*time.Millisecond {
		t.Fatalf("busy job returned after %v, before its timeout", elapsed)
	}
	if err := windows.TerminateJobObject(job, 1); err != nil {
		t.Fatalf("terminate job: %v", err)
	}
	if err := waitWindowsJobEmpty(job, 5*time.Second); err != nil {
		t.Fatalf("job after termination: %v", err)
	}
	if err := waitWindowsJobEmpty(windows.Handle(0x7fffffff), time.Second); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
		t.Fatalf("bogus job err=%v, want ERROR_INVALID_HANDLE", err)
	}
}

func TestCovR3Win07CleanFailedEnrolledLaunchTerminatesSuspendedProcess(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	ping := covR3win07Executable(t, "ping.exe")
	info := covR3win07CreateProcess(t, []string{ping, "-n", "60", "127.0.0.1"}, false, windows.CREATE_SUSPENDED, nil)
	waitHandle := covR3win07DuplicateWaitHandle(t, info.Process)
	if err := windows.AssignProcessToJobObject(job, info.Process); err != nil {
		_ = cleanFailedEnrolledLaunch(info, job)
		_ = windows.Close(waitHandle)
		t.Fatalf("assign suspended ping to job: %v", err)
	}
	threadHandle, processHandle, jobHandle := info.Thread, info.Process, job
	if err := cleanFailedEnrolledLaunch(info, job); err != nil {
		_ = windows.Close(waitHandle)
		// In a job (the CI runner's), terminating the job ends the suspended process, so
		// the cleanup's following TerminateProcess fails with access denied; outside a
		// job the same sequence must succeed, so only skip there.
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) && covR3win07CurrentProcessInJob() {
			t.Skip("needs a job-free test process: in this job, cleanFailedEnrolledLaunch's job termination already ended the suspended process, so its TerminateProcess fails with access denied")
		}
		t.Fatalf("cleanFailedEnrolledLaunch: %v", err)
	}
	covR3win07AssertExited(t, waitHandle, 5*time.Second)
	_ = windows.Close(waitHandle)
	covR3win07AssertHandleInvalid(t, threadHandle, "thread")
	covR3win07AssertHandleInvalid(t, processHandle, "process")
	covR3win07AssertHandleInvalid(t, jobHandle, "job")

	noJobInfo := covR3win07CreateProcess(t, []string{ping, "-n", "60", "127.0.0.1"}, false, windows.CREATE_SUSPENDED, nil)
	noJobWait := covR3win07DuplicateWaitHandle(t, noJobInfo.Process)
	noJobThread, noJobProcess := noJobInfo.Thread, noJobInfo.Process
	if err := cleanFailedEnrolledLaunch(noJobInfo, 0); err != nil {
		_ = windows.Close(noJobWait)
		t.Fatalf("cleanFailedEnrolledLaunch with no job: %v", err)
	}
	covR3win07AssertExited(t, noJobWait, 5*time.Second)
	_ = windows.Close(noJobWait)
	covR3win07AssertHandleInvalid(t, noJobThread, "thread")
	covR3win07AssertHandleInvalid(t, noJobProcess, "process")

	if err := cleanFailedEnrolledLaunch(windows.ProcessInformation{}, 0); err != nil {
		t.Fatalf("cleanFailedEnrolledLaunch zero value: %v", err)
	}
}

func TestCovR3Win07KillOnCloseJobKillsAssignedProcessOnClose(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	jobClosed := false
	defer func() {
		if !jobClosed {
			_ = windows.Close(job)
		}
	}()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	var returned uint32
	if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), &returned); err != nil {
		t.Fatalf("query job limits: %v", err)
	}
	if limits.BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 {
		t.Fatalf("kill-on-close flag missing: LimitFlags=%#x returned=%d", limits.BasicLimitInformation.LimitFlags, returned)
	}
	info := covR3win07StartPingAssigned(t, job, nil, false, 0)
	defer windows.Close(info.Process)
	if err := windows.Close(job); err != nil {
		t.Fatalf("close job: %v", err)
	}
	jobClosed = true
	covR3win07AssertExited(t, info.Process, 5*time.Second)
}
