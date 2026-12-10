package hostruntimecmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
)

// writeServerHeartbeat stands in for the receipt the hostd of generation writes when the server accepted its runtime
// observation (and so marked the machine online), in the format hostruntime.ServerHeartbeatAfter reads.
func writeServerHeartbeat(t *testing.T, stateRoot string, generation uint64) {
	t.Helper()
	writeRuntimeRecord(t, stateRoot, "server-heartbeat.json", map[string]any{"schema": "paperboat.server-heartbeat/v1", "worker_generation": generation, "reporter_version": buildinfo.Version, "accepted_at": time.Now().UTC()})
}

// writeWorkerBoot stands in for the boot record a hostd of generation writes when it starts.
func writeWorkerBoot(t *testing.T, stateRoot string, generation uint64) {
	t.Helper()
	writeRuntimeRecord(t, stateRoot, "worker-boot.json", map[string]any{"schema": "paperboat.worker-boot/v1", "os_boot_id": "boot", "generation": generation, "started_at": time.Now().UTC()})
}

func writeRuntimeRecord(t *testing.T, stateRoot, name string, record map[string]any) {
	t.Helper()
	body, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stateRoot, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stateRoot, "runtime", name), body, 0o600); err != nil {
		t.Fatal(err)
	}
}
