package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"syscall"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// ErrLegacyCarrierRunning is a refusal to perform the first independent
// carrier transition while the installation still runs an embedded peer.
var ErrLegacyCarrierRunning = errors.New("This first update requires the existing Paperboat runtime to be stopped. Finish active sessions and SSH connections before stopping the native service, then retry.")

// ErrInsufficientSpace is a refusal because the disk that holds the installation has no room for the
// file being staged. Staging removes its partial file, so nothing was changed.
var ErrInsufficientSpace = errors.New("there is not enough free disk space to stage the installation")

// ErrNoPendingInstallation is a rollback that found no installation journal: the install already committed (a bound
// install commits inside install-supplied), so there is nothing to undo.
var ErrNoPendingInstallation = errors.New("the installation already committed, so there is nothing to roll back")

// ErrUpdateNotReady is an installation whose new version did not come up healthy before it was committed. It
// does not say the previous version is back: a restore step may have failed too (RestoredNotReady).
var ErrUpdateNotReady = errors.New("the new version did not become ready")

// InstallRecordUnreadableError is an uninstall refused before it changed anything: the install record exists but
// could not be read or trusted, and it names the login user whose processes and home files uninstall must clean up.
// Fix is the one shell command that clears the cause (its paths quoted); it removes the record unless KeepsRecord.
type InstallRecordUnreadableError struct {
	Path        string
	Err         error // not unwrapped: the step is reading, and the remedy is Fix
	Fix         string
	KeepsRecord bool   // Fix repairs the record's folder in place
	sudo        string // "sudo " outside user mode
}

func (e *InstallRecordUnreadableError) Error() string {
	text := fmt.Sprintf("the install record %s cannot be read (%v), so uninstall removed nothing. To uninstall, run "+
		"`%s`, then `%spb uninstall` again", e.Path, e.Err, e.Fix, e.sudo)
	if !e.KeepsRecord {
		text += "; files Paperboat made in the login user's home then stay"
	}
	return text
}

// UpdateNotReadyError is ErrUpdateNotReady with the step that failed, as the privileged step reported it
// ("pb: cause: ..."), so the caller can show it where the step's own output is not visible (--json, an SSH log).
type UpdateNotReadyError struct{ Step string }

const failedStepMarker = "; failed step: "

func (e *UpdateNotReadyError) Error() string {
	// Only built from the privileged step's exit 79, which it uses only once every restore step finished.
	restored := ErrUpdateNotReady.Error() + ", so the previous version was restored"
	if e.Step == "" {
		return restored
	}
	return restored + failedStepMarker + e.Step
}

func (e *UpdateNotReadyError) Is(target error) bool { return target == ErrUpdateNotReady }

// RestoredNotReady reports a not-ready install whose previous version is back: every restore step finished.
func RestoredNotReady(err error) bool {
	return errors.Is(err, ErrUpdateNotReady) && !errors.Is(err, service.ErrLifecycleRollbackIncomplete)
}

// installFailure keeps diagnostics available to the existing final caller while
// excluding paths, process output, identities and parser input from presentation.
type installFailure struct {
	message string
	causes  []error
}

func (e *installFailure) Error() string   { return e.message }
func (e *installFailure) Unwrap() []error { return e.causes }
func hostInstallFailure(message string, causes ...error) error {
	retained := make([]error, 0, len(causes))
	for _, cause := range causes {
		if cause != nil {
			retained = append(retained, cause)
		}
	}
	if len(retained) == 0 {
		return nil
	}
	return &installFailure{message: message, causes: retained}
}

// A missing object authorizes recovery only when the complete bounded cause
// tree proves absence. Cleanup or native probe failures must fail closed.
func installNotExistOnly(err error) bool {
	if err == nil {
		return false
	}
	pending := []error{err}
	nodes := 0
	leaves := 0
	for len(pending) > 0 {
		node := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		nodes++
		if nodes > 32 || node == nil {
			return false
		}
		value := reflect.ValueOf(node)
		switch value.Kind() {
		case reflect.Pointer, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func, reflect.Chan:
			if value.IsNil() {
				return false
			}
		}
		if many, ok := node.(interface{ Unwrap() []error }); ok {
			children := many.Unwrap()
			if len(children) == 0 {
				return false
			}
			pending = append(pending, children...)
			continue
		}
		if one, ok := node.(interface{ Unwrap() error }); ok {
			child := one.Unwrap()
			if child == nil {
				return false
			}
			pending = append(pending, child)
			continue
		}
		if !os.IsNotExist(node) && node != os.ErrNotExist {
			return false
		}
		leaves++
	}
	return leaves > 0
}

func removeInstallFile(path string) error {
	err := os.Remove(path)
	if installNotExistOnly(err) {
		return nil
	}
	return err
}

// FailureMessage returns the curated installation failure message. It never
// contains paths, process output or identities, so callers may present it.
func FailureMessage(err error) (string, bool) {
	var failure *installFailure
	if !errors.As(err, &failure) || failure.message == "" {
		return "", false
	}
	// Cleanup wrappers keep the original failure as their first cause; report
	// the innermost curated message, which names the step that failed.
	for len(failure.causes) > 0 {
		var inner *installFailure
		if !errors.As(failure.causes[0], &inner) || inner.message == "" {
			break
		}
		failure = inner
	}
	return failure.message, true
}

// MaxFailureDetail bounds FailureDetail.
const MaxFailureDetail = 1024

// FailureDetail names every failed step of an error tree and its cause as one line, for a status file or log the
// user reads after the command is gone. Only text written in this program or by the operating system is kept:
// curated step messages, a file error's operation and native error, and the well-known causes below. Any other
// error may hold private text (a path, a command's payload), so it is never formatted: it is stood for by what
// it wraps, or by its type.
// knownFailureCauses are fixed public messages, safe to show as they are.
var knownFailureCauses = []error{fs.ErrPermission, fs.ErrNotExist, fs.ErrExist, context.DeadlineExceeded, context.Canceled, ErrInvalidRequest, ErrNotPrivileged}

func FailureDetail(err error) (detail string) {
	// A broken Error or Unwrap must not interrupt the cleanup that reports it.
	defer func() {
		if recover() != nil {
			detail = ""
		}
	}()
	budget := 64
	detail = strings.Join(strings.Fields(failureDetail(err, 0, &budget)), " ")
	if len(detail) > MaxFailureDetail {
		detail = strings.ToValidUTF8(detail[:MaxFailureDetail], "")
	}
	return detail
}

func failureDetail(err error, depth int, budget *int) string {
	if err == nil || depth > 32 || *budget <= 0 {
		return ""
	}
	*budget--
	var children []error
	switch wrapped := err.(type) {
	case interface{ Unwrap() []error }:
		children = wrapped.Unwrap()
	case interface{ Unwrap() error }:
		children = []error{wrapped.Unwrap()}
	}
	var parts []string
	for _, child := range children {
		if part := failureDetail(child, depth+1, budget); part != "" && !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	below := strings.Join(parts, "; ")
	prefix := ""
	switch typed := err.(type) {
	case *installFailure:
		prefix = typed.message
	case *fs.PathError:
		prefix = typed.Op
	case *os.LinkError:
		prefix = typed.Op
	case *os.SyscallError:
		prefix = typed.Syscall
	case interface{ FailureDetail() string }:
		// An external command (systemctl, launchctl, sc.exe): its tool, exit code and bounded, sanitized reason.
		return typed.FailureDetail()
	case interface{ Unwrap() []error }:
		return below
	case syscall.Errno:
		return typed.Error()
	default:
		if slices.Contains(knownFailureCauses, err) {
			return err.Error()
		}
		if below == "" {
			return reflect.TypeOf(err).String()
		}
		return below
	}
	if below == "" {
		return prefix
	}
	return prefix + ": " + below
}

// SuppliedExecutableError names why a binary offered to `pb install` is
// refused and what to do about it. It is an invalid-request failure.
type SuppliedExecutableError struct{ Path, Reason, Fix string }

func (e *SuppliedExecutableError) Error() string {
	return "the executable " + e.Path + " " + e.Reason + "; " + e.Fix + ", then run `pb install` again"
}
func (e *SuppliedExecutableError) Is(target error) bool { return target == ErrInvalidRequest }
