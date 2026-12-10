//go:build darwin || linux || windows

package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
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
	receipt := serverHeartbeatReceipt{Schema: serverHeartbeatSchema, WorkerGeneration: 3, ReporterVersion: buildinfo.Version, AcceptedAt: time.Now().UTC().Add(time.Hour)}
	if err := writeServerHeartbeatReceipt(ServerHeartbeatReceiptPath(root), receipt); err != nil {
		t.Fatal(err)
	}
	if online, err := ServerHeartbeatAfter(root, 3); online || err != nil {
		t.Fatalf("the old host's receipt: online=%t err=%v", online, err)
	}
	receipt.WorkerGeneration, receipt.AcceptedAt = 4, time.Now().UTC().Add(-time.Minute)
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

// Restored from main TestWorkerGenerationRequiresStrictDurableState (hostruntimecmd, via readWorkerGeneration +
// decodeStrictFile): WorkerGeneration reads durable boot state a root/elevated pair trusts, so a record with an
// unknown field is hostile/torn state and must be refused, as loadWorkerBoot already refuses it. Mutation:
// readPairStateFile's json.Unmarshal (pair_online.go) ignores unknown fields and accepts the hostile record.
func TestWorkerGenerationRequiresStrictDurableState(t *testing.T) {
	root := t.TempDir()
	runtimeDir := filepath.Join(root, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(runtimeDir, "worker-boot.json")
	write := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"schema":"paperboat.worker-boot/v1","os_boot_id":"boot-1","generation":4,"started_at":"2026-07-26T00:00:00Z"}`)
	if generation, err := WorkerGeneration(root); err != nil || generation != 4 {
		t.Fatalf("valid boot record: generation=%d err=%v", generation, err)
	}
	write(`{"schema":"paperboat.worker-boot/v1","os_boot_id":"boot-1","generation":4,"started_at":"2026-07-26T00:00:00Z","unexpected":true}`)
	if generation, err := WorkerGeneration(root); err == nil {
		t.Fatalf("boot record with unknown field accepted: generation=%d", generation)
	}
}

// Restored from main TestServerHeartbeatReadinessBindsVersionGenerationAndFreshness (hostruntimecmd, via
// checkServerHeartbeatReady): a receipt counts online only when it binds schema, generation, reporter_version and
// accepted_at freshness. The tip's ServerHeartbeatAfter (pair_online.go) takes a threshold generation only and
// ignores ReporterVersion and AcceptedAt, so a wrong-version or stale receipt counts online. Mutation: drop the
// version/freshness binding in ServerHeartbeatAfter.
func TestServerHeartbeatReadinessBindsVersionGenerationAndFreshness(t *testing.T) {
	root := t.TempDir()
	version := buildinfo.Version
	if version == "" {
		version = "test-version"
	}
	now := time.Now().UTC()
	write := func(generation uint64, reporterVersion string, acceptedAt time.Time) {
		receipt := serverHeartbeatReceipt{Schema: serverHeartbeatSchema, WorkerGeneration: generation, ReporterVersion: reporterVersion, AcceptedAt: acceptedAt}
		if err := writeServerHeartbeatReceipt(ServerHeartbeatReceiptPath(root), receipt); err != nil {
			t.Fatal(err)
		}
	}
	online := func(generation uint64) bool {
		got, err := ServerHeartbeatAfter(root, generation)
		if err != nil {
			t.Fatalf("ServerHeartbeatAfter(%d): %v", generation, err)
		}
		return got
	}
	write(5, version, now)
	if !online(4) {
		t.Fatal("fresh current-version receipt from a newer generation was not counted online")
	}
	write(5, version+"-other", now)
	if online(4) {
		t.Errorf("receipt from wrong reporter version %q counted online", version+"-other")
	}
	write(4, version, now)
	if online(4) {
		t.Errorf("receipt from the pre-restart generation counted online")
	}
	write(5, version, now.Add(-24*time.Hour))
	if online(4) {
		t.Errorf("stale receipt accepted 24h ago counted online")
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
