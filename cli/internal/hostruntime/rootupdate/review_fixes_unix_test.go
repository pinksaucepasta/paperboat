//go:build !windows

package rootupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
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

// P7 DeepSeek review: when the start count cannot be written (full or read-only root/update), the start rolls
// back; before, the count never reached 2 and a crashing binary restarted forever.
func TestEarlyStartRollsBackWhenTheCountCannotBeKept(t *testing.T) {
	h := setup(t, oldVersion)
	if _, err := New(h.deps).Now(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.waitExit()
	if err := os.Chmod(statedir.UpdateDir(), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(statedir.UpdateDir(), 0o700) })
	next := h.deps
	next.Version = newVersion
	if err := New(next).EarlyStart(context.Background()); !errors.Is(err, ErrRolledBack) {
		t.Fatalf("err = %v", err)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("binary = %q", got)
	}
}

// P7 DeepSeek review: an install directory the updater cannot write is a local fault, not an invalid release.
func TestStagingFailureIsNotAnInvalidRelease(t *testing.T) {
	h := setup(t, oldVersion)
	dir := filepath.Dir(h.binary)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	_, err := New(h.deps).Now(context.Background())
	if err == nil || errors.Is(err, ErrInvalidRelease) || !strings.Contains(err.Error(), "staging the download") {
		t.Fatalf("err = %v", err)
	}
}
