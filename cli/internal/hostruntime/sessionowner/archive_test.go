package sessionowner

import (
	"testing"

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
