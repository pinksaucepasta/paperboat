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

// name is a Global named object per state root (one in production). It exists while a holder keeps a handle open,
// and Windows closes that handle when the holder dies. Only SYSTEM and Administrators may open it, and a standard
// user cannot create Global objects, so nobody else can hold it.
func name() string {
	sum := sha256.Sum256([]byte(strings.ToLower(statedir.Base())))
	return `Global\PaperboatInstall-` + hex.EncodeToString(sum[:8])
}

// tryMachine creates the Global object: the release function, nil and nil when another process holds it, or the error.
func tryMachine() (func() error, error) {
	object, err := windows.UTF16PtrFromString(name())
	if err != nil {
		return nil, err
	}
	descriptor, err := windows.SecurityDescriptorFromString("D:P(A;;GA;;;SY)(A;;GA;;;BA)")
	if err != nil {
		return nil, err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	// Existence is the lock, not ownership: a mutex is owned by an OS thread, and a goroutine moves between threads.
	handle, err := windows.CreateMutex(&attributes, false, object)
	runtime.KeepAlive(descriptor)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(handle)
		return nil, nil
	}
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) && exists(object) {
		return nil, nil // held, and its SYSTEM/Administrators-only DACL refuses this (non-elevated) token
	}
	if err != nil {
		return nil, fmt.Errorf("creating the Paperboat install lock: %w", err)
	}
	var once sync.Once
	// Once: a second CloseHandle could close a handle another open has since been given.
	return func() (err error) { once.Do(func() { err = windows.CloseHandle(handle) }); return err }, nil
}

// exists tells a held lock that this token may not open (access denied) from one it may not create (not found).
func exists(object *uint16) bool {
	handle, err := windows.OpenMutex(windows.SYNCHRONIZE, false, object)
	if err == nil {
		_ = windows.CloseHandle(handle)
		return true
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
