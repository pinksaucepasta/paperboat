package telemetry

import (
	"encoding/json"
	"math"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
	"github.com/pinksaucepasta/paperboat/shared/telemetry/safe"
)

// ContractSchemaV1 is the language-neutral resource schema shared by the
// server, host runtime, edge and dashboard.
const ContractSchemaV1 = "paperboat.tunnel/v1"

const (
	KindLifecycleEvent = "lifecycle_event"
	KindLifecycleLog   = "lifecycle_log"
)

var (
	resourceIDPattern     = lazyre.New(`^[A-Za-z0-9._:-]{3,128}$`)
	healthResourceKindSet = map[string]struct{}{
		"tunnel": {}, "route": {}, "domain_binding": {}, "connector": {},
	}
	actorTypeSet              = map[string]struct{}{"user": {}, "host": {}, "system": {}, "edge": {}}
	metadataKeyPattern        = lazyre.New(`(?i)(token|secret|private[_-]?key|authorization|password|cookie)`)
	canonicalEventTypePattern = lazyre.New(`^[a-z][a-z0-9_.]{0,79}$`)
)

type CanonicalActor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func validHealthResourceKind(value string) bool {
	_, ok := healthResourceKindSet[value]
	return ok
}

func ValidEventResourceKind(value string) bool {
	return validHealthResourceKind(value) || value == "config_generation" || value == "operation"
}

func ValidActorType(value string) bool {
	_, ok := actorTypeSet[value]
	return ok
}

// ValidOpaqueID is deliberately stricter than the shared JSON schema's broad
// ID syntax. The schema must accept IDs emitted by other implementations, but
// server constructors must not turn a hostname, URL, credential, or control
// string into durable telemetry identity.
func ValidOpaqueID(value string) bool {
	if !resourceIDPattern.MatchString(value) || !utf8.ValidString(value) || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\x00\r\n\t/\\?#@%") {
		return false
	}
	lower := strings.ToLower(value)
	for _, marker := range []string{"authorization", "password", "passwd", "secret", "token", "credential", "cookie", "private_key", "private-key"} {
		if strings.Contains(lower, marker) {
			return false
		}
	}
	// Dotted values without a Paperboat ID namespace are almost certainly a
	// hostname. Namespaced opaque IDs may contain a dot because the external
	// contract permits it, although producers should normally avoid one.
	if strings.Contains(value, ".") && !hasKnownOpaqueNamespace(value) {
		return false
	}
	return true
}

func hasKnownOpaqueNamespace(value string) bool {
	for _, prefix := range []string{
		"account_", "actor_", "assignment_", "certificate_", "connector_", "cor_", "corr_", "correlation_", "cur_", "machine_", "domain_", "edge_", "err_", "event_", "evt_", "gen_", "host_", "log_", "machine_", "op_", "operation_", "prv_", "req_", "request_", "resource_", "route_", "session_", "tunnel_", "tun_",
	} {
		if strings.HasPrefix(strings.ToLower(value), prefix) {
			return true
		}
	}
	return false
}

func ValidOptionalLogIdentity(value string, prefixes ...string) bool {
	if value == "" {
		return true
	}
	if !ValidOpaqueID(value) {
		return false
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(strings.ToLower(value), prefix) {
			return true
		}
	}
	return false
}

func SafeMetadata(input map[string]any) (map[string]any, error) {
	if len(input) > maximumMetadataItems {
		return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
	}
	result, err := sanitizeMetadataMap(input, 0)
	if err != nil {
		return nil, err
	}
	return result, nil
}

func sanitizeMetadataMap(input map[string]any, depth int) (map[string]any, error) {
	if depth > maximumMetadataDepth || len(input) > maximumMetadataItems {
		return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
	}
	result := make(map[string]any, len(input))
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key == "" || len(key) > 128 || !utf8.ValidString(key) || strings.TrimSpace(key) != key || strings.ContainsAny(key, "\x00\r\n\t") || metadataKeyPattern.MatchString(key) {
			return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
		}
		value, err := sanitizeMetadataValue(input[key], depth+1, key)
		if err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, nil
}

func sanitizeMetadataValue(value any, depth int, key string) (any, error) {
	if depth > maximumMetadataDepth {
		return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
	}
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case string:
		return safeMetadataString(typed, key)
	case json.Number:
		return safeJSONNumber(typed)
	case bool:
		return typed, nil
	case int:
		return typed, nil
	case int8:
		return typed, nil
	case int16:
		return typed, nil
	case int32:
		return typed, nil
	case int64:
		return typed, nil
	case uint:
		return typed, nil
	case uint8:
		return typed, nil
	case uint16:
		return typed, nil
	case uint32:
		return typed, nil
	case uint64:
		return typed, nil
	case float32:
		if math.IsNaN(float64(typed)) || math.IsInf(float64(typed), 0) {
			return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
		}
		return typed, nil
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
		}
		return typed, nil
	case []any:
		if len(typed) > maximumMetadataItems {
			return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
		}
		result := make([]any, len(typed))
		for index, item := range typed {
			clean, err := sanitizeMetadataValue(item, depth+1, "")
			if err != nil {
				return nil, err
			}
			result[index] = clean
		}
		return result, nil
	case map[string]any:
		return sanitizeMetadataMap(typed, depth)
	case []string:
		if len(typed) > maximumMetadataItems {
			return nil, safe.NewError(safe.ErrorInvalidString, "construct safe metadata")
		}
		result := make([]any, len(typed))
		for index, item := range typed {
			clean, err := sanitizeMetadataValue(item, depth+1, "")
			if err != nil {
				return nil, err
			}
			result[index] = clean
		}
		return result, nil
	case map[string]string:
		converted := make(map[string]any, len(typed))
		for itemKey, item := range typed {
			converted[itemKey] = item
		}
		return sanitizeMetadataMap(converted, depth)
	default:
		return nil, safe.NewError(safe.ErrorUnsupportedValue, "construct safe metadata")
	}
}

// ValidEventType reports whether value is a canonical lifecycle event type.
func ValidEventType(value string) bool { return canonicalEventTypePattern.MatchString(value) }
