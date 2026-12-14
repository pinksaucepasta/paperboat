package connectorprotocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type connectorVector struct {
	Case               string          `json:"case"`
	Valid              bool            `json:"valid"`
	Type               MessageType     `json:"type"`
	RequestID          string          `json:"request_id"`
	Payload            json.RawMessage `json:"payload"`
	ExpectedGeneration uint64          `json:"expected_generation"`
	ExpectedCanonical  string          `json:"expected_canonical_payload"`
	ExpectedCode       Code            `json:"expected_code"`
}

func TestSharedConnectorV1Vectors(t *testing.T) {
	path := filepath.Join("..", "testdata", "contracts", "connector-v1", "fixtures", "vectors.ndjson")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1024), MaxFrameBytes+64<<10)
	seen := 0
	for scanner.Scan() {
		var vector connectorVector
		if err := decodeStrict(scanner.Bytes(), &vector); err != nil {
			t.Fatalf("vector %d decode: %v", seen, err)
		}
		frame := Frame{Type: vector.Type, Version: ProtocolVersion, RequestID: vector.RequestID, Payload: vector.Payload}
		err := frame.Validate()
		if vector.Valid {
			if err != nil {
				t.Fatalf("%s rejected: %v", vector.Case, err)
			}
			checkSnapshotVector(t, vector)
		} else if err == nil {
			t.Fatalf("%s accepted", vector.Case)
		} else if vector.ExpectedCode != "" && codeOf(err) != vector.ExpectedCode {
			t.Fatalf("%s error code=%q want=%q error=%v", vector.Case, codeOf(err), vector.ExpectedCode, err)
		}
		seen++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if seen < 20 {
		t.Fatalf("vectors=%d want at least 20 normative cases", seen)
	}
}

func checkSnapshotVector(t *testing.T, vector connectorVector) {
	t.Helper()
	if vector.Type != MessageSnapshot {
		return
	}
	var snapshot Snapshot
	if err := json.Unmarshal(vector.Payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("snapshot vector validate: %v", err)
	}
	if vector.ExpectedGeneration != snapshot.Generation || vector.ExpectedCanonical != string(snapshot.Payload) {
		t.Fatalf("snapshot vector generation=%d canonical=%q", snapshot.Generation, snapshot.Payload)
	}
	if !bytes.Equal(snapshot.Payload, []byte(vector.ExpectedCanonical)) {
		t.Fatal("shared canonical snapshot bytes changed")
	}
}

func TestSharedConnectorFixtureRejectsUnknownAndTrailingData(t *testing.T) {
	frame := Frame{Type: MessageAck, Version: ProtocolVersion, RequestID: "req_1", Payload: json.RawMessage(`{"account_id":"acct_1"} {}`)}
	if err := frame.Validate(); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("trailing payload error=%v", err)
	}
	duplicate := Frame{Type: MessageAck, Version: ProtocolVersion, RequestID: "req_1", Payload: json.RawMessage(`{"account_id":"acct_1","account_id":"acct_2"}`)}
	if err := duplicate.Validate(); !errors.Is(err, ErrMalformedFrame) {
		t.Fatalf("duplicate payload error=%v", err)
	}
}

// Edge and host update independently: a field or minor version one side adds must not drop the
// frame (the 2026-11-04 control-HTTP outage), while another major and authorization claims stay refused.
func TestWireToleratesUnknownFieldsAndMinorVersions(t *testing.T) {
	if err := decodeTolerant([]byte(`{"type":"ack","version":"1.7","request_id":"req_1","payload":{},"extra":true}`), &Frame{}); err != nil {
		t.Fatalf("unknown frame field rejected: %v", err)
	}
	if err := decodeTolerant([]byte(`{"type":"ack","version":"1.0","request_id":"req_1","payload":{},"payload":{}}`), &Frame{}); err == nil {
		t.Fatal("duplicate key accepted")
	}
	if err := decodeStrict([]byte(`{"x":1}`), &IngressDecision{}); err == nil {
		t.Fatal("unknown field in an authorization claim accepted")
	}
	// A frame stamp is the sender's build version; the hello exchange is the gate, so a newer
	// release's stamp (another minor or major) never cuts a released peer off.
	for version, want := range map[string]bool{"1.0": true, "1.7": true, "2.0": true, "0.9": true, "1": false, "1.x": false, "": false} {
		if compatibleVersion(version) != want {
			t.Errorf("compatibleVersion(%q) = %v, want %v", version, !want, want)
		}
	}
	current := Frame{Type: MessageAck, Version: ProtocolVersion, RequestID: "req_1", Payload: json.RawMessage(`{"account_id":"acct_1"}`)}
	newer := current
	newer.Version = "2.0"
	if fmt.Sprint(newer.Validate()) != fmt.Sprint(current.Validate()) {
		t.Fatalf("frame stamped by a newer major judged differently: %v vs %v", newer.Validate(), current.Validate())
	}
}

// TestVersionNegotiationPicksInsideBothRanges: a newer peer offering a wider range still meets a
// released one, and a welcome inside the range the client offered is accepted even when it is not
// this build's own version.
func TestVersionNegotiationPicksInsideBothRanges(t *testing.T) {
	for _, c := range []struct{ min, max, want string }{
		{ProtocolVersion, ProtocolVersion, ProtocolVersion},
		{MinProtocolVersion, "1.9", ProtocolVersion},
		{"0.1", "7.0", ProtocolVersion},
	} {
		if got, err := NegotiateVersion(c.min, c.max); err != nil || got != c.want {
			t.Errorf("NegotiateVersion(%s, %s) = %q, %v; want %q", c.min, c.max, got, err, c.want)
		}
	}
	for _, c := range [][2]string{{"7.0", "7.3"}, {"0.1", "0.9"}, {"1.9", "1.0"}, {"x", "1.0"}} {
		if _, err := NegotiateVersion(c[0], c[1]); !errors.Is(err, ErrProtocolIncompatible) {
			t.Errorf("NegotiateVersion(%s, %s) err=%v, want incompatible", c[0], c[1], err)
		}
	}
}

// codeOf returns the typed protocol error code carried by err, or "" for other errors
// (CodeOf before its removal; its bounded traversal is errors.As here).
func codeOf(err error) Code {
	var typed *Error
	if errors.As(err, &typed) && typed != nil {
		return typed.Code
	}
	return ""
}
