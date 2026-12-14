package rootupdate

import (
	"context"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// An update over the version a killed pb install left running supersedes that install: its pending mark goes with
// the swap, or the next start would undo the update back to the install's previous files (review of 3d66d73d35).
// An update that never swaps leaves the mark for recovery.
func TestUpdateSupersedesAKilledInstallsPendingMark(t *testing.T) {
	h := setup(t, oldVersion)
	if err := os.WriteFile(statedir.InstallPendingFile(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.deps.CheckBinary = func(string) error { return os.ErrPermission }
	if _, err := New(h.deps).Now(context.Background()); err == nil {
		t.Fatal("an update over a refused binary succeeded")
	}
	if _, err := os.Lstat(statedir.InstallPendingFile()); err != nil {
		t.Fatalf("an update that did not swap removed the install's mark: %v", err)
	}
	h.deps.CheckBinary = func(string) error { return nil }
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	if _, err := os.Lstat(statedir.InstallPendingFile()); !os.IsNotExist(err) {
		t.Fatalf("the swap kept the killed install's mark: %v", err)
	}
}
