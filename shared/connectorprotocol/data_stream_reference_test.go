package connectorprotocol

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"strings"
	"testing"
)

const testSupportReference = "support_0a1b2c3d-4e5f-4a7b-8c9d-0e1f2a3b4c5d"

func rawStreamOpen(t *testing.T, fields map[string]any) *bytes.Buffer {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var wire bytes.Buffer
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(len(payload)))
	wire.Write(header[:])
	wire.Write(payload)
	return &wire
}

func streamOpenFields(open StreamOpen) map[string]any {
	var fields map[string]any
	payload, _ := json.Marshal(open)
	_ = json.Unmarshal(payload, &fields)
	return fields
}

func TestStreamOpenSupportReferenceRoundTrip(t *testing.T) {
	open := testStreamOpen()
	open.SupportReference = testSupportReference
	var wire bytes.Buffer
	if err := WriteStreamOpen(&wire, open); err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadStreamOpen(&wire)
	if err != nil || decoded != open {
		t.Fatalf("decoded = %+v, %v", decoded, err)
	}
}

// An older edge never sends the field: the preface stays exactly as before.
func TestStreamOpenWithoutSupportReferenceOmitsField(t *testing.T) {
	var wire bytes.Buffer
	if err := WriteStreamOpen(&wire, testStreamOpen()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(wire.String(), "support_reference") {
		t.Fatalf("absent reference was written: %q", wire.String())
	}
	decoded, err := ReadStreamOpen(&wire)
	if err != nil || decoded.SupportReference != "" {
		t.Fatalf("decoded = %+v, %v", decoded, err)
	}
}

// An older device decodes into a struct without the field; the tolerant
// decoder must ignore it rather than refuse the stream.
func TestStreamOpenSupportReferenceIgnoredByOlderReader(t *testing.T) {
	open := testStreamOpen()
	open.SupportReference = testSupportReference
	payload, _ := json.Marshal(open)
	type olderStreamOpen struct {
		Protocol, Version, AccountID, TunnelID, ConnectorID, SessionID string
		ProcessGeneration, Generation                                  uint64
		RouteID, RequestID, Kind                                       string
	}
	var older olderStreamOpen
	if err := decodeTolerant(payload, &older); err != nil {
		t.Fatalf("older reader refused the new field: %v", err)
	}
}

func TestStreamOpenSupportReferenceRejectsJunk(t *testing.T) {
	junk := []string{"support_x", "<script>", "support_0A1B2C3D-4E5F-4A7B-8C9D-0E1F2A3B4C5D", testSupportReference + "\n", strings.Repeat("a", 4096), "request_1"}
	for _, value := range junk {
		open := testStreamOpen()
		open.SupportReference = value
		if open.Validate() == nil {
			t.Fatalf("Validate accepted %q", value)
		}
		if WriteStreamOpen(&bytes.Buffer{}, open) == nil {
			t.Fatalf("WriteStreamOpen sent %q", value)
		}
		fields := streamOpenFields(testStreamOpen())
		fields["support_reference"] = value
		decoded, err := ReadStreamOpen(rawStreamOpen(t, fields))
		if err != nil {
			t.Fatalf("a junk diagnostic label refused the stream: %v", err)
		}
		if decoded.SupportReference != "" {
			t.Fatalf("junk reference %q survived decoding", value)
		}
	}
}
