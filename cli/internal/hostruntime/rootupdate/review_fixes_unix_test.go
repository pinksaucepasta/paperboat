//go:build !windows

package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// P7 review (high): a root/update another account could write (created first by a login user, or opened up) is
// refused: nothing is staged, kept or restored from it. Before, MkdirAll succeeded silently and pb.previous plus
// pending.json became attacker input to a root "restore".
func TestUpdateRefusesAStateDirOthersCanWrite(t *testing.T) {
	h := setup(t, oldVersion)
	if err := os.Chmod(statedir.UpdateDir(), 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("Now with a world-writable update dir: err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" || h.source.fetches() != 0 {
		t.Fatalf("binary %q, fetches %d", got, h.source.fetches())
	}
	// A planted pending record + "previous" binary is never restored at start.
	if err := os.WriteFile(PreviousBinary(), []byte("planted"), 0o755); err != nil {
		t.Fatal(err)
	}
	planted, _ := json.Marshal(Pending{From: "2026.12.1.1", To: oldVersion, Starts: 5, PreviousLength: 7})
	if err := os.WriteFile(updatePath(pendingName), planted, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New(h.deps).EarlyStart(context.Background()); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("EarlyStart: err = %v", err)
	}
	if err := New(h.deps).ConfirmOrRollback(context.Background(), func(context.Context) bool { return true }); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("ConfirmOrRollback: err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("planted previous restored: %q", got)
	}
}

// A root/update that is a link to somewhere else is refused too.
func TestUpdateRefusesALinkedStateDir(t *testing.T) {
	h := setup(t, oldVersion)
	elsewhere := t.TempDir()
	if err := os.RemoveAll(statedir.UpdateDir()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, statedir.UpdateDir()); err != nil {
		t.Fatal(err)
	}
	if _, err := New(h.deps).Now(context.Background()); !errors.Is(err, errForeignStateDir) {
		t.Fatalf("err = %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote into the link target: %v", entries)
	}
}
