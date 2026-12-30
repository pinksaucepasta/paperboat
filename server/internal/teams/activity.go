package teams

import (
	"encoding/json"
	"strings"
)

const MaximumActivityMetadataBytes = 4096

// activityMetadata projects known metadata only. Historical unknown keys are never returned.
func activityMetadata(input map[string]any, strict bool) (map[string]any, error) {
	out := make(map[string]any)
	for key, value := range input {
		switch key {
		case "generation", "epoch", "revision", "target_account", "recipient_account", "sender_account", "role", "resource_kind", "resource_id", "permission", "active", "machine_id", "audience", "capabilities", "terminal_session_id", "action", "access_session_id", "attachment_id", "request_id", "source_machine_id", "destination_machine_id", "status", "decision", "repository_id", "version", "published_revision", "assignment_id", "default_version", "previous_owner", "new_owner", "adopted_version", "format", "rows", "since", "until", "tax_id", "intent", "required", "session_seconds", "jit", "exempt", "group_id", "mapped_only", "reason", "gained", "lost", "api_token", "recipe", "kind", "capability", "policy_version", "origin", "session_id", "outcome", "bytes_in", "bytes_out", "peer_endpoint_id", "peer_account_id", "scope_generation", "operation_id", "recording_id", "share_id", "manual_start", "source", "count", "recording_ids", "authorization_id", "client_id", "client_name", "tool", "toolsets", "duration_ms", "hostname", "previous_hostname", "port", "message", "domain", "provider", "issuer", "private":
		default:
			if strict {
				return nil, ErrInvalid
			}
			continue
		}
		raw, err := json.Marshal(value)
		if err != nil || len(raw) > 1024 {
			return nil, ErrInvalid
		}
		switch v := value.(type) {
		case string:
			if len(v) > 512 || strings.ContainsAny(v, "\r\n\x00") {
				return nil, ErrInvalid
			}
		case bool, int, int32, int64, uint, uint32, uint64, float64, json.Number:
		case []string:
			if len(v) > 32 {
				return nil, ErrInvalid
			}
			for _, s := range v {
				if len(s) > 64 || strings.ContainsAny(s, "\r\n\x00") {
					return nil, ErrInvalid
				}
			}
		case []any: // a list read back from the stored event
			if len(v) > 32 {
				return nil, ErrInvalid
			}
			for _, item := range v {
				s, ok := item.(string)
				if !ok || len(s) > 64 || strings.ContainsAny(s, "\r\n\x00") {
					return nil, ErrInvalid
				}
			}
		default:
			return nil, ErrInvalid
		}
		out[key] = value
	}
	raw, err := json.Marshal(out)
	if err != nil || len(raw) > MaximumActivityMetadataBytes {
		return nil, ErrInvalid
	}
	return out, nil
}

// ProjectActivityMetadata returns only the documented metadata keys of an audit event, for
// the audit log's details. Unknown or malformed values are dropped, never returned.
func ProjectActivityMetadata(input map[string]any) map[string]any {
	out, err := activityMetadata(input, false)
	if err != nil {
		return map[string]any{}
	}
	return out
}
