//go:build windows

package sessionowner

import (
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

var waitNamedPipe = windows.NewLazySystemDLL("kernel32.dll").NewProc("WaitNamedPipeW")

// PrepareNativeEndpoint on Windows creates the protected named pipe when its native owner starts; there
// is no filesystem directory to recreate after retirement.
func PrepareNativeEndpoint(d Descriptor) error { return d.Validate() }

// endpointServing reports a named pipe that exists: a pipe lives only while its server process holds it. It asks
// WaitNamedPipe, which never opens the pipe (os.Stat opens it: a client connection to the owner, refused when every
// instance is busy). A free instance answers at once, a busy pipe after 1 ms; a missing pipe returns at once.
func endpointServing(path string) bool {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false
	}
	ok, _, callErr := waitNamedPipe.Call(uintptr(unsafe.Pointer(name)), 1)
	return ok != 0 || errors.Is(callErr, windows.ERROR_SEM_TIMEOUT)
}

// SessionsEndpoint is the named pipe of the sessions owner for generation (Descriptor.Validate requires it).
func SessionsEndpoint(generation string) string { return pipeEndpoint(SessionsInstance, generation) }
