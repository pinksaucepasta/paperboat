package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/daemoncmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// daemonDial is a local API request whose dial failed, as the client returns it.
func daemonDial(errno syscall.Errno) error {
	cause := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", errno)}
	return &url.Error{Op: "Get", URL: "http://paperboat.local/v1/snapshot", Err: errors.Join(localapi.ErrTransportUnavailable, cause)}
}

// daemonStopped is what pb status returns when the socket is missing and starting the service ends with after.
func daemonStopped(after error) error {
	return fmt.Errorf("read local Paperboat status: %w", errors.Join(localDaemonConnectError{socket: "sock", cause: daemonDial(syscall.ENOENT)}, after))
}

// GO-Z, GO-3G: a daemon that is not running is not a crash report; any other failure beside it still is.
func TestAMissingDaemonSocketIsNotReported(t *testing.T) {
	for name, err := range map[string]error{"request": daemonDial(syscall.ENOENT), "status": daemonStopped(context.DeadlineExceeded)} {
		if classifyCommandFailure(err).kind == commandUnexpected {
			t.Fatalf("%s: a missing daemon socket is reported as unexpected", name)
		}
		if message := userFacingError(err); name == "request" && message != localServiceUnavailableMessage {
			t.Fatalf("%s: message = %q", name, message)
		}
	}
	for name, err := range map[string]error{
		"missing file":     &os.PathError{Op: "open", Path: "x", Err: syscall.ENOENT},
		"no descriptors":   daemonDial(syscall.EMFILE),
		"failed restart":   daemonStopped(errors.Join(errors.New("install Paperboat local daemon service"), errors.New("prepare service config root"))),
		"missing sibling":  errors.Join(daemonDial(syscall.ENOENT), &os.PathError{Op: "open", Path: "x", Err: syscall.ENOENT}),
		"sentinel and bug": errors.Join(localapi.ErrTransportUnavailable, errors.New("bug")),
	} {
		if classifyCommandFailure(err).kind != commandUnexpected {
			t.Fatalf("%s: a genuine failure is no longer reported", name)
		}
	}
}

// GO-1M: a file this account may not use is a refusal the user fixes; any other file failure is still reported.
func TestARefusedFileIsNotReported(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM} {
		cause := fmt.Errorf("read preferences: %w", &os.PathError{Op: "lstat", Path: "preferences.json", Err: errno})
		err := preferenceLoadFailure{cause: cause}
		if kind := classifyCommandFailure(err).kind; kind != commandRejected {
			t.Fatalf("%v: kind = %v, want commandRejected", errno, kind)
		}
		if userFacingError(err) != err.Error() {
			t.Fatalf("%v: message = %q", errno, userFacingError(err))
		}
	}
	if err := (preferenceLoadFailure{cause: &os.PathError{Op: "read", Path: "preferences.json", Err: syscall.EIO}}); classifyCommandFailure(err).kind != commandUnexpected {
		t.Fatal("an I/O error is no longer reported")
	}
}

// GO-46: a command's own refusal is not sent as an exception; failures of the same commands still are.
func TestSetupRefusalsAreNotCaptured(t *testing.T) {
	refusal := classifyCommandFailure(commandRejection{reason: commandRejectUpdateSource})
	if capturesSetupFailure(refusal.kind, "update", refusal.owner) {
		t.Fatal("the unreadable-source refusal is captured")
	}
	for name, err := range map[string]error{
		"verification": hostinstall.ErrUpdateVerificationFailed,
		"transport":    daemonDial(syscall.ECONNREFUSED),
	} {
		failure := classifyCommandFailure(err)
		if !capturesSetupFailure(failure.kind, "update", failure.owner) {
			t.Fatalf("%s: a failed update is no longer captured", name)
		}
	}
}

// GO-4F: a transfer cut short is the link's failure; an unexpected EOF elsewhere stays a bug report.
func TestACutTransferIsNotReported(t *testing.T) {
	for _, err := range []error{io.ErrUnexpectedEOF, fmt.Errorf("patch: %w", io.ErrUnexpectedEOF)} {
		if kind := classifyCommandFailure(transferCut(err)).kind; kind != commandOperational {
			t.Fatalf("%v: kind = %v, want commandOperational", err, kind)
		}
	}
	for name, err := range map[string]error{
		"outside a transfer": io.ErrUnexpectedEOF,
		"bare end of stream": transferCut(io.EOF),
		"with another fault": transferCut(errors.Join(io.ErrUnexpectedEOF, errors.New("bug"))),
	} {
		if classifyCommandFailure(err).kind != commandUnexpected {
			t.Fatalf("%s: no longer reported", name)
		}
	}
}

// GO-N: the daemon commands' exit status passes through; it was already reported where it failed.
func TestADaemonExitStatusIsNotReportedAgain(t *testing.T) {
	if kind := classifyCommandFailure(daemoncmd.ExitCodeError{}).kind; kind != commandNativeExit {
		t.Fatalf("kind = %v, want commandNativeExit", kind)
	}
	if err := errors.Join(daemoncmd.ExitCodeError{}, errors.New("bug")); classifyCommandFailure(err).kind != commandUnexpected {
		t.Fatal("a fault beside the exit status is no longer reported")
	}
}

// GO-6G: a command on a computer that was never added is a refusal; another preparation step with the same cause is
// still reported.
func TestACommandOnAnUnaddedComputerIsNotReported(t *testing.T) {
	cause := &os.PathError{Op: "lstat", Path: "machine-registration.json", Err: syscall.ENOENT}
	err := commandPreparationFailure{step: prepareMachineNotAdded, cause: cause}
	if kind := classifyCommandFailure(err).kind; kind != commandRejected {
		t.Fatalf("kind = %v, want commandRejected", kind)
	}
	if message := userFacingError(err); message != err.Error() {
		t.Fatalf("message = %q", message)
	}
	for name, other := range map[string]error{
		"unreadable registration": commandPreparationFailure{step: prepareMachineRegistration, cause: cause},
		"not added and a fault":   errors.Join(err, errors.New("bug")),
	} {
		if classifyCommandFailure(other).kind != commandUnexpected {
			t.Fatalf("%s: no longer reported", name)
		}
	}
}
