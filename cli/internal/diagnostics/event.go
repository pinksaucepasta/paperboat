// Package diagnostics keeps pb's bounded, redacted event log on disk and packs it into a bundle for support.
package diagnostics

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const EventSchemaV1 = "paperboat.diagnostic-event/v1"

var ErrInvalid = errors.New("invalid diagnostic event")

// Filesystem validation keeps a stable public error while fault projection can
// still inspect the original OS cause without formatting paths or values.
type diagnosticValidationError struct{ cause error }

func (*diagnosticValidationError) Error() string           { return ErrInvalid.Error() }
func (e *diagnosticValidationError) Unwrap() []error       { return []error{ErrInvalid, e.cause} }
func (*diagnosticValidationError) DiagnosticStage() string { return "diagnostic_storage" }
func (*diagnosticValidationError) DiagnosticCode() string  { return "diagnostic_storage_unavailable" }
func invalidDiagnostic(cause error) error {
	if cause == nil {
		return ErrInvalid
	}
	return &diagnosticValidationError{cause: cause}
}

var allowedFields = map[string]bool{
	"process_id":      true,
	"hop_source_file": true, "hop_source_line": true, "hop_label": true,
	"range_start": true, "range_end": true, "stream_id": true,
	"stream_offset": true, "stream_length": true, "datagram_checksum": true, "timer_type": true, "timer_unix_us": true, "stream_local_limit": true, "stream_remote_limit": true,
	"rtt_us": true, "rtt_variance_us": true, "bytes_in_flight": true,
	"congestion_window": true, "limit": true, "gc_count": true,
	"gc_pause_us": true, "sched_pause_us": true, "dropped": true,
	"direction": true, "bytes": true, "engine_label": true, "peer_label": true, "endpoint_label": true,
	"trace_id": true, "quic_id": true, "event": true, "packet_type": true,
	"packet_number": true, "close_frame": true, "pto_count": true, "initiator": true,
	"trigger": true, "application_close": true, "stage": true, "failed": true,
	"sessions": true, "predicate_present": true, "allowed": true,
	"resource_present": true, "peer_found": true, "resource_found": true, "capability_found": true,
	"direction_found": true, "observed_unix_us": true,
	"attempt_id": true, "caller": true, "connection_id": true, "step": true, "step_id": true, "duration_ms": true,
	"session_id": true, "process_generation": true, "config_generation": true, "config_content_hash": true,
	"capability": true, "generation": true, "operation": true, "outcome": true,
	"path_category": true, "phase": true, "reason": true, "relay_region": true,
	"retry_class": true, "state": true, "transport": true,
	"cause": true, "error_type": true, "error_chain": true, "quic_error": true,
	"component": true, "service_component": true, "errno": true, "http_status": true,
	"source_file": true, "source_function": true, "source_line": true,
	"sdk_submissions_dropped": true, "sdk_http_failures": true, "sdk_http_refused": true, "delta": true,
	"after_backoff": true, "first_in_process": true, "error_class": true, "caller_canceled": true, // identity renewal
	"kind": true, // relay connect/read failure type
	"code": true,
}

type Event struct {
	Schema           string            `json:"schema"`
	At               time.Time         `json:"at"`
	Category         string            `json:"category"`
	Code             string            `json:"code"`
	Severity         string            `json:"severity"`
	SupportReference string            `json:"support_reference,omitempty"`
	Fields           map[string]string `json:"fields,omitempty"`
}

func NewEvent(at time.Time, category, code, severity string, fields map[string]string) (Event, error) {
	event := Event{Schema: EventSchemaV1, At: at.UTC(), Category: category, Code: code, Severity: severity, Fields: cloneFields(fields)}
	if event.Validate() != nil {
		return Event{}, ErrInvalid
	}
	return event, nil
}

func NewEventWithSupportReference(at time.Time, category, code, severity, reference string, fields map[string]string) (Event, error) {
	event, err := NewEvent(at, category, code, severity, fields)
	if err != nil {
		return Event{}, err
	}
	event.SupportReference = reference
	if event.Validate() != nil {
		return Event{}, ErrInvalid
	}
	return event, nil
}

func (e Event) Validate() error {
	if e.Schema != EventSchemaV1 || e.At.IsZero() || e.At.Location() != time.UTC || !safeIdentifier(e.Category, 32) || !safeIdentifier(e.Code, 64) || e.Severity != "info" && e.Severity != "warning" && e.Severity != "error" || len(e.Fields) > 16 || e.SupportReference != "" && !supportref.Valid(e.SupportReference) {
		return ErrInvalid
	}
	for key, value := range e.Fields {
		limit := 128
		if key == "error_chain" {
			limit = 1024
		}
		// Doctor reasons are locally produced check summaries, never raw probe errors.
		if e.Category == "doctor" && key == "reason" {
			if value == "" || len(value) > 512 || strings.ContainsAny(value, "\x00\r\n") {
				return ErrInvalid
			}
			continue
		}
		// An error's own words, and only in the form that has everything else replaced already.
		if key == "error_message" || key == "message" {
			if value == "" || redact.ErrorText(value) != value {
				return ErrInvalid
			}
			continue
		}
		if !allowedFields[key] || !safeIdentifier(value, limit) {
			return ErrInvalid
		}
	}
	encoded, err := json.Marshal(e)
	if err != nil || len(encoded)+1 > MaximumRecordBytes {
		return ErrInvalid
	}
	return nil
}

func safeIdentifier(value string, maximum int) bool {
	if value == "" || len(value) > maximum {
		return false
	}
	for _, character := range value {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("_.:-", character)) {
			return false
		}
	}
	return true
}

func cloneEvent(event Event) Event {
	event.Fields = cloneFields(event.Fields)
	return event
}

func cloneFields(fields map[string]string) map[string]string {
	if len(fields) == 0 {
		return nil
	}
	result := make(map[string]string, len(fields))
	for key, value := range fields {
		result[key] = value
	}
	return result
}
