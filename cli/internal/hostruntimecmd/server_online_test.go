package hostruntimecmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// writeServerHeartbeat stands in for hostd's receipt of a runtime observation the server accepted (and so marked the
// machine online) at accepted, in the receipt format hostruntime.ServerHeartbeatAcceptedSince reads.
func writeServerHeartbeat(t *testing.T, stateRoot string, accepted time.Time) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"schema": "paperboat.server-heartbeat/v1", "worker_generation": 1, "reporter_version": "test", "accepted_at": accepted.UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateRoot, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "runtime", "server-heartbeat.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
}
