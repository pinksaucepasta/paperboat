package connectorprotocol

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	// MaxStreamOpenBytes bounds the complete JSON stream-open preface.  It is
	// intentionally much smaller than a configuration frame: the preface
	// carries identity and route metadata, never credentials or body bytes.
	MaxStreamOpenBytes = 16 << 10
	streamOpenHeader   = 4
	// InspectorHTTP carries one bounded, already-authorized inspector HTTP
	// operation from the edge to the resource owner's daemon. It never carries
	// ordinary application traffic or opens an origin connection.
	InspectorHTTP         = "inspector_http"
	BrowserTerminalOutput = "browser_terminal_output"
)

// StreamOpen is the canonical connector-v1 data-stream admission preface.
// The carrier's authenticated control session supplies bearer credentials;
// this preface repeats only the identity and generation needed to bind an
// individual stream to one exact route and request.
type StreamOpen struct {
	Protocol          string `json:"protocol"`
	Version           string `json:"version"`
	AccountID         string `json:"account_id"`
	TunnelID          string `json:"tunnel_id"`
	ConnectorID       string `json:"connector_id"`
	SessionID         string `json:"session_id"`
	ProcessGeneration uint64 `json:"process_generation"`
	Generation        uint64 `json:"generation"`
	RouteID           string `json:"route_id"`
	RequestID         string `json:"request_id"`
	Kind              string `json:"kind"`
	// SupportReference is the visitor request's support reference (support_
	// plus a version 4 UUID), so the edge's and the device's lines about one
	// request share one ID. Optional: older edges omit it and older devices
	// ignore it. Diagnostic only; it never takes part in authorization.
	SupportReference string `json:"support_reference,omitempty"`
	// ResumeID names a resumable upgraded stream (shared/connectorprotocol/
	// resume). Zero means the stream is not resumable; then ResumeFrom and
	// AttachSeq must be zero too. A non-zero AttachSeq marks a reattach of a
	// parked stream: ResumeFrom is the sender's received application-byte count.
	ResumeID   ResumeID `json:"resume_id,omitzero"`
	ResumeFrom uint64   `json:"resume_from,omitempty"`
	AttachSeq  uint64   `json:"attach_seq,omitempty"`
}

// ResumeID is the 128-bit random identifier of a resumable stream, encoded on
// the wire as 32 lowercase hex characters.
type ResumeID [16]byte

func (id ResumeID) IsZero() bool { return id == ResumeID{} }

func (id ResumeID) MarshalText() ([]byte, error) {
	out := make([]byte, hex.EncodedLen(len(id)))
	hex.Encode(out, id[:])
	return out, nil
}

func (id *ResumeID) UnmarshalText(text []byte) error {
	if len(text) != hex.EncodedLen(len(id)) {
		return ErrInvalidInput
	}
	var decoded ResumeID
	if _, err := hex.Decode(decoded[:], text); err != nil {
		return ErrInvalidInput
	}
	*id = decoded
	return nil
}

func (s StreamOpen) Validate() error {
	if s.Protocol != ProtocolName || !compatibleVersion(s.Version) ||
		ValidateIdentifier(s.AccountID) != nil || ValidateIdentifier(s.TunnelID) != nil ||
		ValidateIdentifier(s.ConnectorID) != nil || ValidateIdentifier(s.SessionID) != nil ||
		ValidateIdentifier(s.RouteID) != nil || ValidateIdentifier(s.RequestID) != nil ||
		s.ProcessGeneration == 0 || s.Generation == 0 {
		return ErrInvalidInput
	}
	if len(s.Kind) == 0 || len(s.Kind) > MaxIdentifierBytes || !validStreamKind(s.Kind) {
		return ErrInvalidInput
	}
	if s.SupportReference != "" && !supportref.Valid(s.SupportReference) {
		return ErrInvalidInput
	}
	if s.ResumeID.IsZero() && (s.ResumeFrom != 0 || s.AttachSeq != 0) {
		return ErrInvalidInput
	}
	return nil
}

func validStreamKind(kind string) bool {
	switch kind {
	case "connector_ready", "tcp_public", "http_browser", "http", "https", "h2c", "websocket", "sse", "grpc", "tcp_private", PrivateAccessHTTP, PrivateAccessTCP, InspectorHTTP, BrowserTerminalOutput, Goaway:
		return true
	default:
		return false
	}
}

// WriteStreamOpen writes one strict length-prefixed stream-open preface.
// The length covers JSON only and is bounded before allocation by readers.
func WriteStreamOpen(writer io.Writer, stream StreamOpen) error {
	if writer == nil || stream.Validate() != nil {
		return ErrInvalidInput
	}
	payload, err := json.Marshal(stream)
	if err != nil {
		return CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	if len(payload) == 0 || len(payload) > MaxStreamOpenBytes-streamOpenHeader {
		return ErrFrameTooLarge
	}
	var header [streamOpenHeader]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	if _, err := writeAllStreamOpen(writer, header[:]); err != nil {
		return CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	if _, err := writeAllStreamOpen(writer, payload); err != nil {
		return CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	return nil
}

// ReadStreamOpen reads one strict stream-open preface.  Unknown fields,
// duplicate keys, trailing data, and invalid identity are rejected before a
// caller can bridge application bytes.
func ReadStreamOpen(reader io.Reader) (StreamOpen, error) {
	if reader == nil {
		return StreamOpen{}, ErrInvalidInput
	}
	var header [streamOpenHeader]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return StreamOpen{}, CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	length := int(binary.BigEndian.Uint32(header[:]))
	if length <= 0 {
		return StreamOpen{}, ErrMalformedFrame
	}
	if length > MaxStreamOpenBytes-streamOpenHeader {
		return StreamOpen{}, ErrFrameTooLarge
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return StreamOpen{}, CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	var stream StreamOpen
	if err := decodeTolerant(payload, &stream); err != nil {
		return StreamOpen{}, CodeError(ErrMalformedFrame, ReasonMalformed, false, err)
	}
	if stream.SupportReference != "" && !supportref.Valid(stream.SupportReference) {
		// A diagnostic label never refuses traffic: an unrecognised one is dropped.
		stream.SupportReference = ""
	}
	if err := stream.Validate(); err != nil {
		return StreamOpen{}, err
	}
	return stream, nil
}

func writeAllStreamOpen(writer io.Writer, payload []byte) (int, error) {
	total := 0
	for total < len(payload) {
		written, err := writer.Write(payload[total:])
		total += written
		if err != nil {
			return total, err
		}
		if written == 0 {
			return total, io.ErrShortWrite
		}
	}
	return total, nil
}
