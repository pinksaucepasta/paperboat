package sessionowner

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/store"
)

// One archived record that describes no stopped session once refused every new terminal of the machine.
func TestArchivedHistoryLeavesOutARecordItCannotRead(t *testing.T) {
	good := store.Session{ID: "good", Name: "good", State: "closed", Generation: 1}
	snapshots, stopped := stoppedSnapshots([]store.Session{{ID: "bad", Name: "bad", State: "deleted", Generation: 1}, good})
	if !stopped || len(snapshots) != 1 || snapshots[0].ID != good.ID {
		t.Fatalf("history = %+v, stopped %t", snapshots, stopped)
	}
	if _, stopped := stoppedSnapshots([]store.Session{good, {ID: "running", Name: "running", State: "running", Generation: 1}}); stopped {
		t.Fatal("an owner with a running session was read as stopped")
	}
}

// The store of an owner that still runs, and still writes, says which sessions it holds.
func TestHeldIDsOfALiveOwner(t *testing.T) {
	root := filepath.Join(t.TempDir(), "state")
	durable, err := store.Open(t.Context(), store.Config{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = durable.Close() })
	now := time.Now()
	for id, state := range map[string]string{"run": "running", "done": "closed", "over": "exited"} {
		if err := durable.CreateSession(t.Context(), store.Session{ID: id, Name: id, CWD: root, Columns: 80, Rows: 24, State: state, Generation: 1, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if got := heldIDs(t.Context(), root); !slices.Equal(got, []string{"run"}) {
		t.Fatalf("held %v", got)
	}
	if got := heldIDs(t.Context(), t.TempDir()); got != nil {
		t.Fatalf("held without a store: %v", got)
	}
}
