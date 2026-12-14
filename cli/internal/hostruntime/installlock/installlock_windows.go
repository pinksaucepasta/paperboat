//go:build windows

package installlock

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// protectedPrefix is the pipe namespace only LocalSystem and Administrators may create names in (Tailscale's
// paths.WindowsProtectedPipePrefix, NetBird's ipcauth/pipeserver_windows.go), so no other account can take the name.
const protectedPrefix = `\\.\pipe\ProtectedPrefix\Administrators\`

var waitNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

// name is the lock's pipe per state root (one in production). It exists while a holder keeps its handle open, and
// Windows closes that handle when the holder dies.
func name() string {
	sum := sha256.Sum256([]byte(strings.ToLower(statedir.Base())))
	return protectedPrefix + `Paperboat\install-` + hex.EncodeToString(sum[:8])
}

// tryMachine creates the lock's pipe: the release function, nil and nil when another process holds it, or the error.
// The first instance is created with FILE_FLAG_FIRST_PIPE_INSTANCE, as Tailscale's safesocket (pipe_windows.go,
// through go-winio) and localapi's work pipe do: an existing name is refused, never joined. That refusal and the
// prefix refusing a non-administrator both fail the create, so existence decides: only an administrator or
// LocalSystem can have made the name, so an existing one is a held lock, busy for every caller, elevated or not.
// Shortcut: Windows before 10 1709 / Server 2019 has no protected prefix, where any account could take the name.
func tryMachine() (func() error, error) {
	path := name()
	object, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	// No access for anyone: the holder's handle has what it asked for at creation, and a client connection (an
	// administrator's tool opening the pipe) would keep the name alive after the holder lets go or dies.
	descriptor, err := windows.SecurityDescriptorFromString("D:P")
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	for attempt := 1; ; attempt++ {
		handle, err := windows.CreateNamedPipe(object, windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
			windows.PIPE_TYPE_BYTE|windows.PIPE_REJECT_REMOTE_CLIENTS, 1, 0, 0, 0, &attributes)
		runtime.KeepAlive(descriptor)
		if err == nil {
			return release(handle), nil
		}
		held, probeErr := exists(object)
		if held {
			return nil, nil
		}
		if probeErr == nil && errors.Is(err, windows.ERROR_ACCESS_DENIED) && attempt < 3 {
			continue // the holder let go between the two calls
		}
		if probeErr != nil {
			err = errors.Join(err, fmt.Errorf("checking whether it is held: %w", probeErr))
		}
		return nil, fmt.Errorf("the Paperboat install lock %s could not be created (%w): run the command from an "+
			"administrator terminal; if it already is one, something that isn't Paperboat's lock may hold the name, "+
			"so restart Windows and run the command again", path, err)
	}
}

func release(handle windows.Handle) func() error {
	var once sync.Once
	// Once: a second CloseHandle could close a handle another open has since been given.
	return func() (err error) { once.Do(func() { err = windows.CloseHandle(handle) }); return err }
}

// exists asks WaitNamedPipe, which never opens the pipe (any account may ask; sessionowner.endpointServing does the
// same): a free instance answers at once, a busy one after 1 ms, a missing pipe at once with not found. Any other
// answer is an error, never read as missing.
func exists(object *uint16) (bool, error) {
	ok, _, err := waitNamedPipe.Call(uintptr(unsafe.Pointer(object)), 1)
	switch {
	case ok != 0 || errors.Is(err, windows.ERROR_SEM_TIMEOUT):
		return true, nil
	case errors.Is(err, windows.ERROR_FILE_NOT_FOUND):
		return false, nil
	default:
		return false, err
	}
}
