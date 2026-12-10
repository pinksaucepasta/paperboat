//go:build darwin || linux || windows

package runtime

import (
	"os"
	"testing"
	"time"
)

// Pairing reports success only once the server accepted a runtime observation made after the restart (the server marks
// the machine online in that request). The receipt hostd writes is read back by ServerHeartbeatAcceptedSince: none
// yet, or one older than since (the previous host child's), is not online. Mutation: drop the since comparison and the
// stale receipt counts; write the receipt anywhere but ServerHeartbeatReceiptPath and the fresh one is not found.
func TestServerHeartbeatAcceptedSince(t *testing.T) {
	root := t.TempDir()
	accepted := time.Now().UTC()
	if online, err := ServerHeartbeatAcceptedSince(root, accepted); online || err != nil {
		t.Fatalf("no receipt: online=%t err=%v", online, err)
	}
	receipt := serverHeartbeatReceipt{Schema: serverHeartbeatSchema, WorkerGeneration: 1, ReporterVersion: "test", AcceptedAt: accepted}
	if err := writeServerHeartbeatReceipt(ServerHeartbeatReceiptPath(root), receipt); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAcceptedSince(root, accepted); !online || err != nil {
		t.Fatalf("receipt accepted at since: online=%t err=%v", online, err)
	}
	if online, err := ServerHeartbeatAcceptedSince(root, accepted.Add(time.Millisecond)); online || err != nil {
		t.Fatalf("receipt older than since: online=%t err=%v", online, err)
	}
	if err := os.WriteFile(ServerHeartbeatReceiptPath(root), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAcceptedSince(root, accepted); online || err == nil {
		t.Fatalf("torn receipt: online=%t err=%v", online, err)
	}
}
