package connectorprotocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

var stableEndpointIDPattern = lazyre.New(`^endpoint_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// ConfigSnapshot is the durable-tunnel configuration the control plane signs into a connector snapshot, the machine
// caches, and both validate with ParseConfigSnapshot. Its canonical JSON (sorted keys) is what the content hash covers, so
// the presence of every key is part of the contract: unset pointer members are written as null, and only the three
// omitempty members are left out when empty.
type ConfigSnapshot struct {
	Schema           string        `json:"schema"`
	Kind             string        `json:"kind"`
	TunnelID         string        `json:"tunnel_id"`
	Generation       uint64        `json:"generation"`
	Name             string        `json:"name"`
	DesiredState     string        `json:"desired_state"`
	AccessMode       string        `json:"access_mode"`
	StableEndpointID string        `json:"stable_endpoint_id"`
	StableEndpoint   string        `json:"stable_endpoint"`
	ExpiresAt        *time.Time    `json:"expires_at"`
	Routes           []ConfigRoute `json:"routes"`
}

// ConfigRoute is one route of a ConfigSnapshot.
type ConfigRoute struct {
	ID                      string  `json:"id"`
	Name                    string  `json:"name"`
	Protocol                string  `json:"protocol"`
	MatchType               string  `json:"match_type"`
	MatchHostname           string  `json:"match_hostname,omitempty"`
	WildcardSuffix          string  `json:"wildcard_suffix,omitempty"`
	PathPrefix              *string `json:"path_prefix"`
	OriginScheme            string  `json:"origin_scheme"`
	OriginAddress           string  `json:"origin_address"`
	ServiceID               string  `json:"service_id,omitempty"` // the published service this route opens
	PreserveHost            bool    `json:"preserve_host"`
	HostOverride            *string `json:"host_override"`
	TLSVerification         string  `json:"tls_verification"`
	TLSServerName           *string `json:"tls_server_name"`
	TLSCA                   *string `json:"tls_ca,omitempty"`
	MTLSCredentialReference *string `json:"mtls_credential_reference"`
	TLSPin                  *string `json:"tls_pin"`
	ConnectTimeoutMs        int32   `json:"connect_timeout_ms"`
	IdleTimeoutMs           int32   `json:"idle_timeout_ms"`
	MaxConcurrentStreams    int32   `json:"max_concurrent_streams"` // 0 is no limit
	DesiredState            string  `json:"desired_state"`
	ProxyProtocol           string  `json:"proxy_protocol,omitempty"` // udp: "first" or "every" packet starts with a PROXY v2 header
}

// ParseConfigSnapshot is the one validator of a tunnel configuration snapshot (the control plane before it stores one,
// the machine and the edge on read): strict shape, identity, access-mode rules, route rules, and no credential material.
func ParseConfigSnapshot(payload []byte, tunnelID string, generation uint64) (ConfigSnapshot, error) {
	if err := rejectSnapshotCredentialMaterial(payload); err != nil {
		return ConfigSnapshot{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil || fields == nil {
		return ConfigSnapshot{}, ErrSnapshotRejected
	}
	for _, field := range []string{"schema", "kind", "tunnel_id", "generation", "name", "desired_state", "access_mode", "stable_endpoint_id", "stable_endpoint", "expires_at", "routes"} {
		if _, ok := fields[field]; !ok {
			return ConfigSnapshot{}, fmt.Errorf("%w: snapshot field %s is required", ErrSnapshotRejected, field)
		}
	}
	var snapshot ConfigSnapshot
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&snapshot); err != nil {
		return ConfigSnapshot{}, fmt.Errorf("%w: snapshot shape: %w", ErrSnapshotRejected, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return ConfigSnapshot{}, ErrSnapshotRejected
	}
	if snapshot.Schema != "paperboat.tunnel/v1" || snapshot.Kind != "tunnel_config_snapshot" || snapshot.TunnelID != tunnelID || snapshot.Generation != generation || strings.TrimSpace(snapshot.Name) != snapshot.Name || len(snapshot.Name) == 0 || len(snapshot.Name) > 80 || snapshot.DesiredState != "active" && snapshot.DesiredState != "paused" && snapshot.DesiredState != "deleted" || snapshot.AccessMode != "public" && snapshot.AccessMode != "private" && snapshot.AccessMode != "team" || snapshot.Routes == nil || !stableEndpointIDPattern.MatchString(snapshot.StableEndpointID) || !validWireStableEndpoint(snapshot.StableEndpoint) {
		return ConfigSnapshot{}, ErrSnapshotRejected
	}
	var rawRoutes []json.RawMessage
	if err := json.Unmarshal(fields["routes"], &rawRoutes); err != nil || len(rawRoutes) != len(snapshot.Routes) {
		return ConfigSnapshot{}, ErrSnapshotRejected
	}
	for index, route := range snapshot.Routes {
		var routeFields map[string]json.RawMessage
		if err := json.Unmarshal(rawRoutes[index], &routeFields); err != nil || routeFields == nil {
			return ConfigSnapshot{}, ErrSnapshotRejected
		}
		for _, field := range []string{"id", "name", "protocol", "match_type", "path_prefix", "origin_scheme", "origin_address", "preserve_host", "host_override", "tls_verification", "tls_server_name", "mtls_credential_reference", "connect_timeout_ms", "idle_timeout_ms", "max_concurrent_streams", "desired_state"} {
			if _, ok := routeFields[field]; !ok {
				return ConfigSnapshot{}, fmt.Errorf("%w: route field %s is required", ErrSnapshotRejected, field)
			}
		}
		if (route.Protocol == "tls" || route.Protocol == "tcp" || route.Protocol == "udp") && snapshot.AccessMode != "public" {
			return ConfigSnapshot{}, ErrSnapshotRejected
		}
		if err := validateWireConfigRoute(route); err != nil {
			return ConfigSnapshot{}, fmt.Errorf("%w: route %d: %w", ErrSnapshotRejected, index, err)
		}
	}
	return snapshot, nil
}

func validWireStableEndpoint(value string) bool {
	if len(value) < len("https://a") || len(value) > 264 || strings.TrimSpace(value) != value {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Port() != "" || parsed.Host == "" || parsed.Host != strings.ToLower(parsed.Host) || !wireHostnamePattern(parsed.Host) {
		return false
	}
	return true
}

func wireHostnamePattern(value string) bool {
	if len(value) == 0 || len(value) > 253 {
		return false
	}
	for index, char := range value {
		if !((char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '.' || char == '-') || index == 0 && char == '-' || index == len(value)-1 && char == '-' {
			return false
		}
	}
	return true
}

func validateWireConfigRoute(route ConfigRoute) error {
	if ValidateIdentifier(route.ID) != nil || strings.TrimSpace(route.Name) != route.Name || len(route.Name) == 0 || len(route.Name) > 80 || strings.TrimSpace(route.OriginAddress) != route.OriginAddress || !ValidOriginAddressSize(route.OriginScheme, route.OriginAddress) || strings.ContainsAny(route.OriginAddress, "\r\n@") {
		return ErrInvalidInput
	}
	if (route.Protocol == "udp") != (route.OriginScheme == "udp") || route.ProxyProtocol != "" && (route.Protocol != "udp" || route.ProxyProtocol != "first" && route.ProxyProtocol != "every") {
		return ErrInvalidInput
	}
	switch route.Protocol {
	case "http":
		if route.OriginScheme == "tcp" {
			return ErrInvalidInput
		}
	case "tcp_private":
		if route.OriginScheme != "tcp" {
			return ErrInvalidInput
		}
	case "tcp", "udp":
		if route.OriginScheme != route.Protocol || route.MatchType != "managed_exact" || route.PathPrefix != nil {
			return ErrInvalidInput
		}
	case "tls":
		if route.OriginScheme != "tcp" || route.MatchType != "managed_exact" || route.MatchHostname == "" || route.WildcardSuffix != "" || route.PathPrefix != nil || route.PreserveHost || route.HostOverride != nil {
			return ErrInvalidInput
		}
	default:
		return ErrInvalidInput
	}
	switch route.MatchType {
	case "managed_exact", "exact":
		if route.MatchHostname == "" || route.WildcardSuffix != "" || !validSnapshotMatchHostname(route.MatchHostname) {
			return ErrInvalidInput
		}
	case "one_label_wildcard":
		if route.MatchHostname != "" || route.WildcardSuffix == "" || !validSnapshotMatchHostname(route.WildcardSuffix) {
			return ErrInvalidInput
		}
	case "catch_all":
		if route.MatchHostname != "" || route.WildcardSuffix != "" {
			return ErrInvalidInput
		}
	default:
		return ErrInvalidInput
	}
	switch route.OriginScheme {
	case "http", "https", "h2c", "unix", "file", "tcp", "udp":
	default:
		return ErrInvalidInput
	}
	switch route.TLSVerification {
	case "not_applicable", "system", "custom_ca", "insecure", "pinned":
	default:
		return ErrInvalidInput
	}
	if route.OriginScheme != "https" && route.TLSVerification != "not_applicable" {
		return ErrInvalidInput
	}
	// The same equivalences the agent enforces (hoststate): a CA exactly for custom_ca, a pin exactly for pinned.
	if route.OriginScheme == "https" && route.TLSVerification == "not_applicable" ||
		(route.TLSVerification == "custom_ca") != (route.TLSCA != nil) ||
		(route.TLSVerification == "pinned") != (route.TLSPin != nil) || route.TLSPin != nil && !originTLSPinPattern.MatchString(*route.TLSPin) {
		return ErrInvalidInput
	}
	if route.OriginScheme != "https" && (route.TLSCA != nil || route.MTLSCredentialReference != nil || route.TLSServerName != nil) {
		return ErrInvalidInput // TLS settings belong to https origins only, as hoststate requires
	}
	if route.PathPrefix != nil && (len(*route.PathPrefix) == 0 || len(*route.PathPrefix) > 512 || !strings.HasPrefix(*route.PathPrefix, "/") || strings.ContainsAny(*route.PathPrefix, "\r\n")) {
		return ErrInvalidInput
	}
	if route.HostOverride != nil && (len(*route.HostOverride) == 0 || len(*route.HostOverride) > 253 || strings.TrimSpace(*route.HostOverride) != *route.HostOverride) {
		return ErrInvalidInput
	}
	if route.TLSServerName != nil && (len(*route.TLSServerName) == 0 || len(*route.TLSServerName) > 253 || strings.TrimSpace(*route.TLSServerName) != *route.TLSServerName || strings.ContainsAny(*route.TLSServerName, "\r\n")) {
		return ErrInvalidInput
	}
	if route.MTLSCredentialReference != nil && (ValidateCredentialReference(*route.MTLSCredentialReference) != nil || !safeSnapshotCredentialReference(*route.MTLSCredentialReference)) || route.TLSCA != nil && ValidateOriginCA(*route.TLSCA) != nil {
		return ErrInvalidInput
	}
	if route.ConnectTimeoutMs < 100 || route.ConnectTimeoutMs > 120000 || route.IdleTimeoutMs < 1000 || route.IdleTimeoutMs > 3600000 || route.MaxConcurrentStreams < 0 || route.MaxConcurrentStreams > 100000 || route.DesiredState != "active" && route.DesiredState != "disabled" && route.DesiredState != "deleted" {
		return ErrInvalidInput
	}
	return nil
}

func ValidCode(code Code) bool {
	switch code {
	case CodeInvalidInput, CodeMalformedFrame, CodeFrameTooLarge, CodeSnapshotRejected:
		return true
	default:
		return false
	}
}

// canonicalJSON validates duplicate keys, depth, trailing data and forbidden
// secret-bearing fields before a payload is hashed or handed to an applier.
func canonicalJSON(data []byte, limit int) ([]byte, error) {
	if len(data) == 0 || len(data) > limit || rejectDuplicateKeys(data) != nil {
		return nil, ErrInvalidInput
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeValue(decoder, 0)
	if err != nil {
		return nil, ErrInvalidInput
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrInvalidInput
	}
	if err := rejectSecretFields(value); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > limit {
		return nil, ErrInvalidInput
	}
	return encoded, nil
}

func decodeValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > MaxJSONDepth {
		return nil, errors.New("JSON nesting exceeds limit")
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case json.Delim:
		switch value {
		case '{':
			object := make(map[string]any)
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key := keyToken.(string)
				child, err := decodeValue(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				object[key] = child
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return object, nil
		case '[':
			values := make([]any, 0)
			for decoder.More() {
				child, err := decodeValue(decoder, depth+1)
				if err != nil {
					return nil, err
				}
				values = append(values, child)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return values, nil
		default:
			return nil, errors.New("invalid delimiter")
		}
	default:
		return token, nil
	}
}

func rejectSecretFields(value any) error {
	var visit func(any) error
	visit = func(current any) error {
		switch value := current.(type) {
		case map[string]any:
			for key, child := range value {
				normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(key))
				switch normalized {
				case "accesstoken", "apikey", "authorization", "clientsecret", "cookie", "headers", "password", "privatekey", "refreshtoken", "requestbody", "requestheaders", "responsebody", "responseheaders", "secret", "sessiontoken", "setcookie", "token":
					return ErrInvalidInput
				}
				if err := visit(child); err != nil {
					return err
				}
			}
		case []any:
			for _, child := range value {
				if err := visit(child); err != nil {
					return err
				}
			}
		case string:
			upper := strings.ToUpper(strings.TrimSpace(value))
			if strings.HasPrefix(upper, "BEARER ") || strings.Contains(upper, "BEGIN PRIVATE KEY") {
				return ErrInvalidInput
			}
			if parsed, err := url.Parse(value); err == nil && parsed.IsAbs() {
				if parsed.User != nil {
					return ErrInvalidInput
				}
				for key := range parsed.Query() {
					normalized := strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(key))
					switch normalized {
					case "accesstoken", "apikey", "authorization", "clientsecret", "password", "refreshtoken", "secret", "sessiontoken", "token":
						return ErrInvalidInput
					}
				}
			}
		}
		return nil
	}
	return visit(value)
}
