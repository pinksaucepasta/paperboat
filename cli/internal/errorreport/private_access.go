package errorreport

import (
	"errors"
	"syscall"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// PrivateAccessCode names the failed step of a private machine access stream: dial, handshake, half_close or copy.
// A reset by either end outranks the step that met it. The code goes to CaptureFailure at the step's own call site.
func PrivateAccessCode(step string, err error) string {
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || isReset(err) {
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

// isReset is the Windows case: the peer's reset arrives as WSAECONNRESET, which is not syscall.ECONNRESET there.
func isReset(err error) bool {
	var errno syscall.Errno
	return errors.As(err, &errno) && reporting.ErrnoCause(errno) == "connection_reset"
}
