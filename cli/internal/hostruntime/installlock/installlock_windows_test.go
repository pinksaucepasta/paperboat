//go:build windows

package installlock

import (
	"context"
	"errors"
	"testing"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"golang.org/x/sys/windows"
)

// The machine lock is a Global object per state root (elevated: cli/tools/win-test-exec/elevated_tests.txt): held
// while its handle is open, refused to a second taker, free again once closed.
// Mutation that fails it: tryMachine treating ERROR_ALREADY_EXISTS as taken.
func TestTheMachineLockIsAGlobalObject(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	release, err := Try()
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("a second Try of the machine lock = %v", err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	again, err := Try()
	if err != nil {
		t.Fatalf("Try after the holder released = %v", err)
	}
	_ = again()
}

// Our DACL never refuses SYSTEM or an elevated administrator, so access denied there means another program made an
// object with the lock's name (squatting it with a DACL that refuses everyone): the elevated caller fails at once
// with that error, never waits for it as a busy lock (elevated: cli/tools/win-test-exec/elevated_tests.txt).
// Mutation that fails it: tryMachine probing for an existing object without the statedir.Privileged check.
func TestTheMachineLockRefusesAnObjectSomeoneElseMadeAtOnce(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	object, err := windows.UTF16PtrFromString(name())
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P") // no access for anyone
	if err != nil {
		t.Fatal(err)
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	squatter, err := windows.CreateMutex(&attributes, false, object)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(squatter)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	start := time.Now()
	release, err := Wait(ctx)
	if release != nil || errors.Is(err, ErrBusy) || !errors.Is(err, windows.ERROR_ACCESS_DENIED) || time.Since(start) > 5*time.Second {
		t.Fatalf("Wait with a squatted name = %v after %v, want the access-denied error at once", err, time.Since(start))
	}
}
