package updated

import (
	"errors"
	"strings"
)

var ErrInstallationPending = errors.New("complete Paperboat enrollment before managing updates")

var ErrCustomInstallation = errors.New("The installed Paperboat is a custom build, which cannot use official updates. To switch, run `pb update --force` (it may interrupt running work) or install an official bundle with `pb update --from <file.pb-update>`.")

const maxControlErrorMessage = 2048

// ControlError is a bounded diagnostic returned by the local managed updater.
// Code remains stable for automation; Message carries local recovery evidence
// so pb update does not collapse every signing, staging, or SCM failure into a
// generic check_failed string.
type ControlError struct {
	Code      string
	Message   string
	operation string
}

func (e *ControlError) Error() string {
	if e == nil {
		return ""
	}
	if e.Message == "" {
		return e.Code
	}
	return e.Code + ": " + e.Message
}

// DiagnosticStage identifies the bounded local updater operation that
// returned the control error. The operation comes from the fixed request
// protocol, never from the server's free-form message.
func (e *ControlError) DiagnosticStage() string {
	if e == nil {
		return "control_request"
	}
	switch e.operation {
	case "check":
		return "update_check"
	case "download":
		return "update_download"
	case "install":
		return "update_install"
	default:
		return "control_request"
	}
}

// DiagnosticCode retains only known protocol error codes. Unknown server
// values and the bounded but free-form message stay out of local diagnostics.
func (e *ControlError) DiagnosticCode() string {
	if e == nil {
		return "control_request_failed"
	}
	switch e.Code {
	case "invalid_request":
		return "updater_invalid_request"
	case "custom_installation":
		return "updater_custom_installation"
	case "approval_required":
		return "updater_approval_required"
	case "candidate_changed":
		return "updater_candidate_changed"
	case "active_terminal_sessions":
		return "updater_active_terminal_sessions"
	case "activation_unavailable":
		return "updater_activation_unavailable"
	case "recovery_required":
		return "updater_recovery_required"
	case "release_not_found":
		return "updater_release_not_found"
	case "update_failed":
		return "updater_update_failed"
	case "check_failed":
		return "updater_check_failed"
	default:
		return "control_request_failed"
	}
}

// DiagnosticStatus marks the busy refusal (another update or activation owns the machine) as a 409 conflict, so
// fault projection records it as rejected rather than a failure (GO-4N); real failures keep status 0 and report.
func (e *ControlError) DiagnosticStatus() int {
	// Only the bare refusal: the updater joins real local faults (unreadable handoff) onto the same code, and their
	// message then carries more than the sentinel text; those stay failures.
	if e != nil && e.Code == "activation_pending" && e.Message == activationPendingMessage {
		return 409
	}
	return 0
}

// activationPendingMessage is ErrActivationPending's text (the variable is Unix-only; the client builds everywhere).
const activationPendingMessage = "verified update activation is owned by the persistent recovery helper"

func boundedControlErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	message := strings.Map(func(character rune) rune {
		if character == '\x00' || character == '\r' || character == '\n' || character < 0x20 && character != '\t' {
			return ' '
		}
		return character
	}, err.Error())
	if len(message) > maxControlErrorMessage {
		message = message[:maxControlErrorMessage]
	}
	return message
}

func validControlErrorMessage(message string) bool {
	if len(message) > maxControlErrorMessage {
		return false
	}
	for _, character := range message {
		if character == '\x00' || character == '\r' || character == '\n' || character < 0x20 && character != '\t' {
			return false
		}
	}
	return true
}

func validControlResponseError(status, code, message string) bool {
	if !validControlErrorMessage(message) {
		return false
	}
	if status == "error" {
		return code != ""
	}
	return code == "" && message == ""
}
