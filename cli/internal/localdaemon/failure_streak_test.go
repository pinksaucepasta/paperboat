package localdaemon

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// A machine list cache that cannot be read (the daemon starts with no machines) was a log line, and a corrupt one
// was not even that: 1000 failed reads are one report, the save that replaces the cache one recovery.
func TestInventoryCacheFailuresAreReportedOncePerStreak(t *testing.T) {
	var failed, recovered int
	t.Cleanup(errorreport.Install(nil))
	t.Cleanup(errorreport.InstallFaultObserver(func(_ context.Context, f errorreport.Fault) {
		if f.SourceFile != "inventory_cache.go" {
			return
		}
		if f.Outcome == "success" {
			recovered++
		} else {
			failed++
		}
	}))
	now := time.Date(2026, 12, 15, 5, 0, 0, 0, time.UTC)
	cache := filepath.Join(shorttemp.Dir(t), InventoryCacheFile)
	store, err := localapi.NewSnapshotStore(&localapi.Snapshot{Schema: localapi.SnapshotSchemaV1, Generation: 1, ObservedAt: now, DaemonState: "starting", DaemonVersion: buildinfo.Version})
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := NewInventory(InventoryConfig{Source: &scriptedMachineSource{}, Store: store, RefreshInterval: time.Second, RequestTimeout: time.Second, Clock: func() time.Time { return now }, CachePath: cache})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte(`[{"id":`), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		inventory.restoreCachedMachines()
	}
	if failed != 1 || recovered != 0 {
		t.Fatalf("1000 reads of a corrupt cache: %d failures, %d recoveries reported; want 1 and 0", failed, recovered)
	}
	inventory.saveCachedMachines([]localapi.MachineStatus{{ID: "machine_peer"}})
	if failed != 1 || recovered != 1 {
		t.Fatalf("after the cache was saved: %d failures, %d recoveries; want 1 and 1", failed, recovered)
	}
}
