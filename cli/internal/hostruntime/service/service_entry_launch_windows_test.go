//go:build windows

package service

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func TestEnrolledProcessLaunchIsSilentAndSuspended(t *testing.T) {
	want := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW | windows.CREATE_SUSPENDED | windows.EXTENDED_STARTUPINFO_PRESENT)
	if got := userChildCreationFlags(false); got != want {
		t.Fatalf("creation flags=%#x want=%#x", got, want)
	}
	startup := enrolledProcessStartupInfo()
	if startup.Flags&windows.STARTF_USESHOWWINDOW == 0 || startup.ShowWindow != windows.SW_HIDE {
		t.Fatalf("startup does not hide the enrolled process: %+v", startup)
	}
}

// G-09: an SCM stop closes the workload's stop input, which its stdin reads as the end of input (hostd then
// shuts down and sends its offline goodbye); the service's end is never inherited by the workload.
func TestEnrolledProcessStopInputEndsTheWorkloadsStdin(t *testing.T) {
	// The combined startup builder is gone; the stop pipe it built is reproduced directly: an inheritable
	// read end (the workload's stdin) whose write end only the service holds, non-inheritable.
	var stdin, stopInput windows.Handle
	if err := windows.CreatePipe(&stdin, &stopInput, inheritableAttributes(), 1); err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(stdin)
	if err := windows.SetHandleInformation(stopInput, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		t.Fatal(err)
	}
	var flags uint32
	if err := getHandleInformation(stopInput, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Fatalf("stop input inheritable: flags=%#x err=%v", flags, err)
	}
	if err := getHandleInformation(stdin, &flags); err != nil || flags&windows.HANDLE_FLAG_INHERIT == 0 {
		t.Fatalf("workload stdin not inheritable: flags=%#x err=%v", flags, err)
	}
	process := &enrolledProcess{stopInput: stopInput}
	if !process.requestStop() || process.requestStop() {
		t.Fatal("requestStop must close the stop input exactly once")
	}
	var buffer [1]byte
	var read uint32
	if err := windows.ReadFile(stdin, buffer[:], &read, nil); !errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		t.Fatalf("workload stdin after the stop request: read=%d err=%v, want end of input", read, err)
	}
}

// Ported from the deleted TestEnrolledProcessOwnsUsablePrivateStandardHandles: the combined
// enrolledProcessStartupWithStdio builder is gone; the same guarantees live in prepareChildIO
// (the explicit PROC_THREAD_ATTRIBUTE_HANDLE_LIST via cio.attributes). STARTF_USESTDHANDLES is
// set inline in StartUserChild with no seam, so the attribute list is what is pinned here.
func TestEnrolledProcessOwnsUsablePrivateStandardHandles(t *testing.T) {
	cio, err := prepareChildIO(UserChildSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if cio.attributes == nil {
		t.Fatal("standard handles lack an explicit inheritance list")
	}
	if cio.stdin == 0 || cio.stdout == 0 || cio.stderr == 0 {
		t.Fatal("a standard handle was not created")
	}
	var written uint32
	for _, handle := range []windows.Handle{cio.stdout, cio.stderr} {
		if err := windows.WriteFile(handle, []byte("private-probe"), &written, nil); err != nil {
			cio.closeAll()
			t.Fatal(err)
		}
	}
	handles := []windows.Handle{cio.stdin, cio.stdout, cio.stderr}
	cio.closeAll()
	for _, handle := range handles {
		if _, err := windows.GetFileType(handle); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatal("owned standard handle remained open")
		}
	}
}

func TestEnrolledProcessOutputGoesToItsServiceLog(t *testing.T) {
	log := filepath.Join(t.TempDir(), "owner.log")
	if err := os.WriteFile(log, []byte(strings.Repeat("x", serviceLogLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	cio, err := prepareChildIO(UserChildSpec{LogPath: log})
	if err != nil {
		t.Fatal(err)
	}
	var written uint32
	for _, line := range []string{"stdout-line\n", "stderr-line\n"} {
		handle := cio.stdout
		if strings.HasPrefix(line, "stderr") {
			handle = cio.stderr
		}
		if err := windows.WriteFile(handle, []byte(line), &written, nil); err != nil {
			cio.closeAll()
			t.Fatal(err)
		}
	}
	cio.closeAll()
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
