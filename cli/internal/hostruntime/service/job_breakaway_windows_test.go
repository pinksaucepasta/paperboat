//go:build windows

package service

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// startBroken runs whoami.exe with CREATE_BREAKAWAY_FROM_JOB, as the host child starts the sessions process.
func startBroken() error {
	command := exec.Command(filepath.Join(os.Getenv("SystemRoot"), "System32", "whoami.exe"))
	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_BREAKAWAY_FROM_JOB}
	return command.Run()
}

// A process in a user child's kill-on-close job (the host child) can start one outside it: the host child starts a
// missing sessions process that way, and without JOB_OBJECT_LIMIT_BREAKAWAY_OK that start failed with "Access is
// denied" (Server 2022 at boot, before paperboatd's own sessions process had published its endpoint).
func TestUserChildJobLetsTheHostChildStartTheSessionsProcess(t *testing.T) {
	job, err := killOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(job)
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)), nil); err != nil {
		t.Fatal(err)
	}
	const want = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if got := limits.BasicLimitInformation.LimitFlags; got&want != want {
		t.Fatalf("user child job limits = %#x, want kill-on-close and breakaway allowed (%#x)", got, want)
	}
	// The start itself: only where this process may break away (CI runners hold tests in a job that forbids it,
	// and a nested job cannot be left past its parent); an OpenSSH session's job allows it.
	if err := startBroken(); errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Skip("this test process runs in a job that forbids breakaway; the job's limits were checked")
	} else if err != nil {
		t.Fatal(err)
	}
	ready := filepath.Join(t.TempDir(), "in-job")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "-test.run=^TestBreakawayFromTheUserChildJobHelper$")
	helper.Env = append(os.Environ(), "PB_BREAKAWAY_READY="+ready)
	var output bytes.Buffer
	helper.Stdout, helper.Stderr = &output, &output
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(helper.Process.Pid))
	if err != nil {
		_ = helper.Process.Kill()
		t.Fatal(err)
	}
	err = windows.AssignProcessToJobObject(job, process)
	_ = windows.CloseHandle(process)
	if err != nil {
		_ = helper.Process.Kill()
		t.Fatal(err)
	}
	if err := os.WriteFile(ready, nil, 0o600); err != nil {
		_ = helper.Process.Kill()
		_ = helper.Wait()
		t.Fatal(err)
	}
	if err := helper.Wait(); err != nil {
		t.Fatalf("a process in the user child job could not start one outside it: %v\n%s", err, output.String())
	}
}

func TestBreakawayFromTheUserChildJobHelper(t *testing.T) {
	ready := os.Getenv("PB_BREAKAWAY_READY")
	if ready == "" {
		t.Skip("helper process of TestUserChildJobLetsTheHostChildStartTheSessionsProcess")
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("never placed in the job")
		}
	}
	if err := startBroken(); err != nil {
		t.Fatalf("start outside the job: %v", err)
	}
}
