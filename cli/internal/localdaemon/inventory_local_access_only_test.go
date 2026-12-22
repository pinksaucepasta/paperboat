package localdaemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// E2E G-52: pb login right after a container starts asked for a refresh while the machine guard was still
// starting. A local-access-only failure leaves the snapshot degraded and does not fail the refresh.
func TestInventoryRefreshSucceedsWhenOnlyLocalAccessFails(t *testing.T) {
	for _, step := range []string{"guard_connect", "guard_status", "machine_names", "browser_certificate"} {
		t.Run(step, func(t *testing.T) {
			store, err := localapi.NewSnapshotStore(nil)
			if err != nil {
				t.Fatal(err)
			}
			inventory, err := NewInventory(InventoryConfig{
				Source:          &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
				Store:           store,
				RefreshInterval: time.Second,
				RequestTimeout:  time.Second,
				ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error {
					return stepCause{step: step, cause: errors.New("not_found")}
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			inventory.setupSince = time.Unix(1, 0)
			if err := inventory.Refresh(context.Background()); err != nil {
				t.Fatalf("a %s failure failed the refresh: %v", step, err)
			}
			snapshot, err := store.Snapshot(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if snapshot.DaemonState != "degraded" || len(snapshot.Health) == 0 || snapshot.Health[0].Code != "local_access_unavailable" {
				t.Fatalf("snapshot state=%q health=%#v", snapshot.DaemonState, snapshot.Health)
			}
		})
	}
}

// A failure outside those steps (a listener, the server) still fails the refresh.
func TestInventoryRefreshStillFailsOnOtherReconcileFailures(t *testing.T) {
	store, _ := localapi.NewSnapshotStore(nil)
	inventory, err := NewInventory(InventoryConfig{
		Source:            &scriptedMachineSource{results: []machineResult{{machines: []api.UserMachine{{ID: "machine_1", Alias: "studio"}}}}},
		Store:             store,
		RefreshInterval:   time.Second,
		RequestTimeout:    time.Second,
		ReconcileMachines: func(context.Context, []api.UserMachine, Reads) error { return stepFailure{step: "native_listener"} },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := inventory.Refresh(context.Background()); err == nil {
		t.Fatal("a native listener failure passed the refresh")
	}
}
