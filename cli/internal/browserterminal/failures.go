package browserterminal

import (
	"encoding/json"
	"errors"
	"io"
	"strconv"

	"github.com/pinksaucepasta/paperboat/shared/terminalend"
)

type terminalConnectError struct {
	state   string
	code    string
	message string
	details map[string]any
	cause   error
}

func (e *terminalConnectError) Error() string { return e.message }
func (e *terminalConnectError) Unwrap() error { return e.cause }

// Only authored protocol codes cross into browser failure presentation. Remote
// prose and unknown codes may contain private data and are never interpolated.
func browserFileFailure(remoteCode string) (string, string) {
	code := remoteCode
	switch code {
	case "credential_expired", "not_found_or_forbidden", "stale_generation",
		"invalid_path", "invalid_size", "batch_limit", "offset_conflict",
		"state_conflict", "digest_mismatch", "storage_unavailable",
		"insufficient_storage", "file_too_large", "update_in_progress", "file_read_failed",
		"resource_limit", "canceled", "delivery_timeout", "recipient_unavailable",
		"capability_required", "capability_disabled", "invalid_request",
		"operation_canceled", "deadline_exceeded", "operation_id_conflict",
		"operation_uncertain", "unavailable":
	default:
		code = "file_failed"
	}
	return code, "The file upload could not finish. Reconnect and retry; no path was pasted."
}

// closeFailure turns the WebSocket close reason into the terminal's outcome: the plan-limit close is a
// denial (no reconnect loop); any other close is a plain end of stream.
// closeFailure turns a WebSocket close into the terminal's outcome. A close without a code (1006: the
// network dropped) or a 1001 (the edge going away) without one of our reasons reconnects. Otherwise the reason is a typed code (shared/terminalend), or the close
// number names it when the reason is empty; the state event carries the typed code, which the console
// branches on and words, plus the raw close number and whether the close was clean.
func closeFailure(code int, reason string, clean bool) error {
	if code == 0 || code == 1006 || code == 1000 && reason == "" {
		return io.EOF
	}
	ended := terminalend.Parse(reason)
	// 1001 (going away: an edge or proxy restarting) reconnects like a dropped network unless its reason is one of
	// ours; proxies put their own prose there.
	if code == 1001 && (reason == "" || ended == terminalend.Protocol) {
		return io.EOF
	}
	if reason == "" {
		ended = terminalend.ForCloseCode(code)
	}
	state := "transport-error"
	switch ended {
	case terminalend.Ended:
		state = "closed"
	case terminalend.NoAccess, terminalend.Revoked, terminalend.Limit:
		state = "denied"
	case terminalend.Moved:
		state = "reconnecting" // pb update moved the terminal: the new generation serves already
	}
	return &terminalConnectError{state: state, code: string(ended), details: map[string]any{"close": code, "clean": clean}}
}

// innermostConnectError prefers the most specific outcome: a transport failure wrapping the socket's
// plan-limit denial is reported as the denial.
func innermostConnectError(err *terminalConnectError) *terminalConnectError {
	for err.cause != nil {
		var inner *terminalConnectError
		if !errors.As(err.cause, &inner) {
			break
		}
		err = inner
	}
	return err
}

// replayGapRejoin reads an attach refusal: a replay_gap whose retained range is coherent is rejoined at its live
// boundary (latest), like pb connect, instead of failing the terminal.
func replayGapRejoin(payload json.RawMessage) (uint64, bool) {
	var serverError struct {
		Code    string `json:"code"`
		Details *struct {
			EarliestSequence uint64 `json:"earliest_sequence"`
			LatestSequence   uint64 `json:"latest_sequence"`
		} `json:"details"`
	}
	if json.Unmarshal(payload, &serverError) != nil || serverError.Code != "replay_gap" || serverError.Details == nil ||
		serverError.Details.EarliestSequence > serverError.Details.LatestSequence {
		return 0, false
	}
	return serverError.Details.LatestSequence, true
}

// attachFailure projects an authenticated attach refusal into the worker state event.
// Only authored codes and cursor values may cross to the page; never remote prose.
func attachFailure(payload json.RawMessage, fromSequence uint64) error {
	var serverError struct {
		Code    string `json:"code"`
		Details struct {
			EarliestSequence uint64 `json:"earliest_sequence"`
			LatestSequence   uint64 `json:"latest_sequence"`
		} `json:"details"`
	}
	_ = json.Unmarshal(payload, &serverError)
	switch serverError.Code {
	case "unavailable", "deadline_exceeded", "update_in_progress":
		return &terminalConnectError{state: "reconnecting", code: "terminal_service_unavailable", message: "The machine's terminal service isn't responding. Retrying."}
	}
	if serverError.Code == "credential_expired" {
		return &terminalConnectError{state: "reconnecting", code: serverError.Code, message: "The short-lived terminal ticket expired. Requesting a fresh ticket."}
	}
	if serverError.Code == "replay_gap" && serverError.Details.EarliestSequence > fromSequence {
		return &terminalConnectError{state: "reconnecting", code: serverError.Code, message: "Some earlier terminal output is no longer available.", details: map[string]any{
			"earliest_sequence": strconv.FormatUint(serverError.Details.EarliestSequence, 10),
			"latest_sequence":   strconv.FormatUint(serverError.Details.LatestSequence, 10),
		}}
	}
	if serverError.Code == "not_found_or_forbidden" || serverError.Code == "stale_generation" {
		return &terminalConnectError{state: "denied", code: serverError.Code, message: "You do not have access to this terminal. Ask its owner to restore access."}
	}
	if serverError.Code == "terminal_closed" || serverError.Code == "closed" {
		return &terminalConnectError{state: "closed", code: serverError.Code, message: "This terminal has closed."}
	}
	return &terminalConnectError{state: "transport-error", code: "protocol_error", message: "The machine could not attach this terminal."}
}
