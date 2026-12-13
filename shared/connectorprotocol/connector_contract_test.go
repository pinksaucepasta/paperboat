package connectorprotocol

import "testing"

// Edge and host update independently: a field or minor version one side adds must not drop the
// message (the 2026-11-04 control-HTTP outage), while authorization claims stay strict.
func TestWireToleratesUnknownFieldsAndMinorVersions(t *testing.T) {
	var envelope struct {
		Type string `json:"type"`
	}
	if err := decodeTolerant([]byte(`{"type":"ack","version":"1.7","extra":true}`), &envelope); err != nil {
		t.Fatalf("unknown field rejected: %v", err)
	}
	if err := decodeTolerant([]byte(`{"type":"ack","type":"ready"}`), &envelope); err == nil {
		t.Fatal("duplicate key accepted")
	}
	if err := decodeStrict([]byte(`{"x":1}`), &IngressDecision{}); err == nil {
		t.Fatal("unknown field in an authorization claim accepted")
	}
	// A stamp is the sender's build version, so a newer release's stamp (another minor or major)
	// never cuts a released peer off.
	for version, want := range map[string]bool{"1.0": true, "1.7": true, "2.0": true, "0.9": true, "1": false, "1.x": false, "": false} {
		if compatibleVersion(version) != want {
			t.Errorf("compatibleVersion(%q) = %v, want %v", version, !want, want)
		}
	}
}
