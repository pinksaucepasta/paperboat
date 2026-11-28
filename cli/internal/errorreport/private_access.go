package errorreport

import (
	"errors"
	"syscall"
)

// PrivateAccessCode names the failed step of a private machine access stream: dial, handshake, half_close or copy.
// A reset by either end outranks the step that met it. The code goes to CaptureFailure at the step's own call site.
func PrivateAccessCode(step string, err error) string {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return "private_access_reset"
	}
	switch step {
	case "dial":
		return "private_access_dial_failed"
	case "handshake":
		return "private_access_handshake_failed"
	case "half_close":
		return "private_access_half_close_failed"
	}
	return "private_access_copy_failed"
}
