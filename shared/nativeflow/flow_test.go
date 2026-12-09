package nativeflow

import (
	"encoding/json"
	"testing"
	"time"
)

// The machine proof covers these bytes: a reorder or a retag breaks every batch.
func TestBatchWire(t *testing.T) {
	at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	end := at.Add(time.Minute)
	raw, err := json.Marshal(Batch{Flows: []Flow{
		{ID: "0123456789abcdef0123456789abcdef", Outcome: "allowed", Consumer: "ssh", Target: "root", AccessSessionID: "a", PeerEndpointID: "e", Mode: "relay", NodeID: "n", StartedAt: at, LastSeen: end, EndedAt: &end, CloseReason: "closed", UploadBytes: 1, DownloadBytes: 2, Count: 1},
		{ID: "fedcba9876543210fedcba9876543210", Outcome: "denied", Reason: "scope", Consumer: "unknown", PeerAccountID: "p", Mode: "unknown", StartedAt: at, LastSeen: at, Count: 3},
	}, Dropped: 4})
	want := `{"flows":[` +
		`{"id":"0123456789abcdef0123456789abcdef","outcome":"allowed","consumer":"ssh","target":"root","access_session_id":"a","peer_endpoint_id":"e","mode":"relay","node_id":"n","started_at":"2030-01-01T00:00:00Z","last_seen":"2030-01-01T00:01:00Z","ended_at":"2030-01-01T00:01:00Z","close_reason":"closed","upload_bytes":1,"download_bytes":2,"count":1},` +
		`{"id":"fedcba9876543210fedcba9876543210","outcome":"denied","reason":"scope","consumer":"unknown","peer_account_id":"p","mode":"unknown","started_at":"2030-01-01T00:00:00Z","last_seen":"2030-01-01T00:00:00Z","upload_bytes":0,"download_bytes":0,"count":3}` +
		`],"dropped":4}`
	if err != nil || string(raw) != want {
		t.Fatalf("batch = %s, %v", raw, err)
	}
	if raw, err := json.Marshal(Receipt{Rejected: []int{1}}); err != nil || string(raw) != `{"rejected":[1]}` {
		t.Fatalf("receipt = %s, %v", raw, err)
	}
}
