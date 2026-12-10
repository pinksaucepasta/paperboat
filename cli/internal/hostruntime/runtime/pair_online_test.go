//go:build darwin || linux || windows

package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Pairing counts a receipt only from a hostd newer than the one that ran before the restart: a receipt of that old
// generation (its late goodbye) is not online, whatever the clocks say. Mutation: compare >= instead of > and the old
// host's receipt counts; write the receipt anywhere but ServerHeartbeatReceiptPath and the new one is not found.
func TestServerHeartbeatAfterCountsOnlyANewerHost(t *testing.T) {
	root := t.TempDir()
	if online, err := ServerHeartbeatAfter(root, 0); online || err != nil {
		t.Fatalf("no receipt: online=%t err=%v", online, err)
	}
	// The old host's receipt, stamped an hour ahead (a clock stepped back since): generation decides, not time.
	receipt := serverHeartbeatReceipt{Schema: serverHeartbeatSchema, WorkerGeneration: 3, ReporterVersion: "test", AcceptedAt: time.Now().UTC().Add(time.Hour)}
	if err := writeServerHeartbeatReceipt(ServerHeartbeatReceiptPath(root), receipt); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 3); online || err != nil {
		t.Fatalf("the old host's receipt: online=%t err=%v", online, err)
	}
	receipt.WorkerGeneration, receipt.AcceptedAt = 4, time.Now().UTC().Add(-time.Hour)
	if err := writeServerHeartbeatReceipt(ServerHeartbeatReceiptPath(root), receipt); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 3); !online || err != nil {
		t.Fatalf("the new host's receipt: online=%t err=%v", online, err)
	}
	if err := os.WriteFile(ServerHeartbeatReceiptPath(root), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 3); online || err == nil {
		t.Fatalf("torn receipt: online=%t err=%v", online, err)
	}
	if err := os.WriteFile(ServerHeartbeatReceiptPath(root), make([]byte, pairStateFileLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 3); online || err == nil {
		t.Fatalf("oversized receipt: online=%t err=%v", online, err)
	}
}

// WorkerGeneration is the boot record hostd writes at each start; none yet is generation 0. Mutation: read another
// file or field and pairing compares against the wrong host.
func TestWorkerGenerationReadsTheBootRecord(t *testing.T) {
	root := t.TempDir()
	if generation, err := WorkerGeneration(root); generation != 0 || err != nil {
		t.Fatalf("no boot record: %d, %v", generation, err)
	}
	state := workerBootState{Schema: workerBootSchemaV1, OSBootID: "boot", Generation: 7, StartedAt: time.Now().UTC()}
	if err := writeWorkerBoot(filepath.Join(root, "runtime", "worker-boot.json"), state); err != nil {
		t.Fatal(err)
	}
	if generation, err := WorkerGeneration(root); generation != 7 || err != nil {
		t.Fatalf("boot record of generation 7: %d, %v", generation, err)
	}
}
