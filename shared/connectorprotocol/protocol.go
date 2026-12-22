// Package connectorprotocol holds the wire contracts the agent carrier, the edge and the server share: the tunnel
// configuration snapshot, carrier stream prefaces (data, private access, ingress, goaway) and their bounds. Byte
// transport, route forwarding and origin proxying belong to their owning packages.
package connectorprotocol

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

const (
	ProtocolName = "paperboat.connector"
	// ProtocolVersion is the version this build writes; readers accept any well-formed version (compatibleVersion).
	ProtocolVersion = "1.0"

	// A frame carries one complete configuration snapshot. The envelope is
	// intentionally larger than MaxSnapshotBytes so the snapshot limit is
	// meaningful on the wire.
	MaxFrameBytes      = MaxSnapshotBytes + 64<<10
	MaxSnapshotBytes   = 4 << 20
	MaxIdentifierBytes = 128
	MaxCredentialRef   = 512
	MaxJSONDepth       = 64
	MaxClockSkew       = 2 * time.Minute
)

var identifierPattern = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$`)
var versionPattern = lazyre.New(`^[0-9]+\.[0-9]+$`)

type Code string

const (
	CodeInvalidInput     Code = "invalid_input"
	CodeMalformedFrame   Code = "malformed_frame"
	CodeFrameTooLarge    Code = "frame_too_large"
	CodeSnapshotRejected Code = "snapshot_rejected"
)

// DisconnectReason is deliberately finite. User-visible diagnostics can map
// these values to recovery text without branching on an error string.
type DisconnectReason string

const (
	ReasonMalformed DisconnectReason = "malformed_message"
)

// Error is the typed boundary error returned by this package. Retryable is a
// protocol decision, not a claim that the caller may repeat an unsafe write.
type Error struct {
	Code       Code
	Reason     DisconnectReason
	Retryable  bool
	RetryAfter time.Duration
	Cause      error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if ValidCode(e.Code) {
		return string(e.Code)
	}
	return "connector operation failed"
}

func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *Error) Is(target error) bool {
	other, ok := target.(*Error)
	return ok && other != nil && e != nil && e.Code == other.Code
}

func (e *Error) Temporary() bool { return e != nil && e.Retryable }

var (
	ErrInvalidInput     = &Error{Code: CodeInvalidInput}
	ErrMalformedFrame   = &Error{Code: CodeMalformedFrame}
	ErrFrameTooLarge    = &Error{Code: CodeFrameTooLarge}
	ErrSnapshotRejected = &Error{Code: CodeSnapshotRejected}
)

func CodeError(base *Error, reason DisconnectReason, retryable bool, cause error) error {
	return &Error{Code: base.Code, Reason: reason, Retryable: retryable, Cause: cause}
}

// validIdentifierText is identifierPattern without the regexp: the edge validates several identifiers per request.
func validIdentifierText(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		alnum := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		if !alnum && (i == 0 || c != '.' && c != '_' && c != ':' && c != '-') {
			return false
		}
	}
	return true
}

func ValidateIdentifier(value string) error {
	if !validIdentifierText(value) || len(value) > MaxIdentifierBytes {
		return ErrInvalidInput
	}
	return nil
}

func ValidateCredentialReference(value string) error {
	if len(value) == 0 || len(value) > MaxCredentialRef || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\r\n") {
		return ErrInvalidInput
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme == "" || parsed.Host != "paperboat" || parsed.User != nil || parsed.Opaque != "" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Path == "" {
		return ErrInvalidInput
	}
	switch parsed.Scheme {
	case "keychain", "credential-manager", "secret-service", "protected-file", "tpm":
		return nil
	default:
		return ErrInvalidInput
	}
}

// IdentityThumbprint returns the RFC 7638-style SHA-256 thumbprint for an
// Ed25519 public key. The canonical JSON member order is part of the identity
// contract and matches the host enrollment store.
func IdentityThumbprint(publicKey ed25519.PublicKey) (string, error) {
	if len(publicKey) != ed25519.PublicKeySize {
		return "", ErrInvalidInput
	}
	canonical := `{"crv":"Ed25519","kty":"OKP","x":"` + base64.RawURLEncoding.EncodeToString(publicKey) + `"}`
	digest := sha256.Sum256([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

// versionKey orders "major.minor" versions; components are capped so the key cannot overflow.
func versionKey(value string) (uint64, bool) {
	if !versionPattern.MatchString(value) {
		return 0, false
	}
	major, minor, ok := parseVersion(value)
	if !ok || major > 1<<20 || minor > 1<<20 {
		return 0, false
	}
	return uint64(major)<<32 | uint64(minor), true
}

func parseVersion(value string) (int, int, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return 0, 0, false
	}
	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	if errMajor != nil || errMinor != nil || major < 0 || minor < 0 || strconv.Itoa(major) != parts[0] || strconv.Itoa(minor) != parts[1] {
		return 0, 0, false
	}
	return major, minor, true
}

// decodeTolerant decodes a wire message that carries no authorization decision: edge and host
// update independently, so a field one side adds must not drop the frame. Size, duplicate keys,
// nesting, trailing data and the receiver's own type and required-value checks stay.
func decodeTolerant(data []byte, target any) error {
	return decodeWire(data, target, false)
}

// decodeStrict is for authorization claims (the hello/auth/renewal/rotation handshake, ingress
// decisions, private access requests): an unknown field there could be a restriction this receiver
// does not understand, so it is refused. New claims ship behind a negotiated capability or version.
func decodeStrict(data []byte, target any) error {
	return decodeWire(data, target, true)
}

func decodeWire(data []byte, target any, exact bool) error {
	if len(data) == 0 || len(data) > MaxFrameBytes || target == nil || rejectDuplicateKeys(data) != nil {
		return ErrMalformedFrame
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if exact {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}

// compatibleVersion accepts any well-formed version: a stamp is the sender's build version, which may be newer than
// this build's, so refusing it would cut peers off from every later release.
func compatibleVersion(value string) bool {
	_, ok := versionKey(value)
	return ok
}

func rejectDuplicateKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var walk func(int) error
	walk = func(depth int) error {
		if depth > MaxJSONDepth {
			return errors.New("JSON nesting exceeds limit")
		}
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delimiter, compound := token.(json.Delim)
		if !compound {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]struct{})
			for decoder.More() {
				keyToken, err := decoder.Token()
				if err != nil {
					return err
				}
				key, ok := keyToken.(string)
				if !ok {
					return errors.New("object key is not a string")
				}
				if _, exists := seen[key]; exists {
					return errors.New("duplicate object key")
				}
				seen[key] = struct{}{}
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		case '[':
			for decoder.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
			_, err = decoder.Token()
			return err
		default:
			return errors.New("unexpected JSON delimiter")
		}
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("trailing JSON")
	}
	return nil
}
