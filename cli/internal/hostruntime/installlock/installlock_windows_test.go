//go:build windows

package installlock

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// The machine lock is a pipe under ProtectedPrefix\Administrators per state root (elevated:
// cli/tools/win-test-exec/elevated_tests.txt): held while its handle is open, refused to a second taker, free again
// once closed; nobody may connect to it; Wait is bounded and takes it once released. Mutation that fails it: tryMachine
// creating the pipe without FILE_FLAG_FIRST_PIPE_INSTANCE (the second Try joins the first's pipe and takes the lock
// too), or with a DACL granting SYSTEM or Administrators access (the client connects).
func TestTheMachineLockIsAProtectedPipe(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	if !strings.HasPrefix(name(), `\\.\pipe\ProtectedPrefix\Administrators\`) {
		t.Fatalf("lock name %s is outside the namespace only administrators may create in", name())
	}
	release, err := Try()
	if err != nil {
		t.Fatal(err)
	}
	if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("a second Try of the machine lock = %v", err)
	}
	// Nobody may connect to the pipe: a client handle would keep the name alive after the holder lets go.
	object, err := windows.UTF16PtrFromString(name())
	if err != nil {
		t.Fatal(err)
	}
	client, err := windows.CreateFile(object, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err == nil {
		_ = windows.CloseHandle(client)
		t.Fatal("an administrator connected to the lock's pipe")
	}
	if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("connecting to the lock's pipe = %v, want access denied", err)
	}
	// Wait is bounded while the lock is held and takes it as soon as the holder lets go.
	bounded, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if busy, err := Wait(bounded); !errors.Is(err, ErrBusy) || busy != nil {
		t.Fatalf("Wait while the lock is held = %v, want ErrBusy when its context ends", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = release() })
	waiting, cancelWait := context.WithTimeout(t.Context(), time.Minute)
	defer cancelWait()
	again, err := Wait(waiting)
	if err != nil {
		t.Fatalf("Wait as the holder released = %v", err)
	}
	if err := again(); err != nil {
		t.Fatal(err)
	}
	last, err := Try()
	if err != nil {
		t.Fatalf("Try after both released = %v", err)
	}
	_ = last()
}

// A standard user (the token UAC gives a non-elevated session) can neither create the lock's name, so no squatting
// with a DACL of its own, nor take the lock; but it sees an install that holds it as busy, not as an opaque error
// (elevated: the test holds the lock as an administrator, then impersonates the unelevated token).
// Mutation that fails it: tryMachine treating access denied as a plain error (the standard user's Try fails instead
// of busy), or as always busy (a free lock reads as busy), or a lock name outside the protected prefix (the
// standard user creates it).
func TestAStandardUserSeesTheLockHeldButCannotTakeOrSquatIt(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	release, err := Try()
	if err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithUnelevatedToken(func() error {
		if busy, err := Try(); !errors.Is(err, ErrBusy) || busy != nil {
			t.Errorf("a standard user's Try while an administrator holds the lock = %v, want ErrBusy", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := release(); err != nil {
		t.Fatal(err)
	}
	if err := windowssecurity.WithUnelevatedToken(func() error {
		object, err := windows.UTF16PtrFromString(name())
		if err != nil {
			return err
		}
		squat, err := windows.CreateNamedPipe(object, windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
			windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 0, 0, 0, nil)
		if err == nil {
			_ = windows.CloseHandle(squat)
			t.Error("a standard user created the lock's name")
		} else if !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Errorf("a standard user creating the lock's name = %v, want access denied", err)
		}
		taken, err := Try()
		if taken != nil {
			_ = taken()
		}
		if taken != nil || errors.Is(err, ErrBusy) || !errors.Is(err, windows.ERROR_ACCESS_DENIED) || !strings.Contains(err.Error(), "administrator terminal") || !strings.Contains(err.Error(), name()) {
			t.Errorf("a standard user's Try of a free lock = %v, want the error naming the lock and an administrator terminal", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, err := Try()
	if err != nil {
		t.Fatalf("an administrator's Try after the standard user's attempts = %v", err)
	}
	_ = again()
}
