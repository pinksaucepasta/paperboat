package rootupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// pb update --from of the running build's own bytes differs only in install labels, which the supplied
// path never sees: verifySupplied's not-newer check (supplied.go) refuses the running version, so
// stageSupplied stages no candidate (the copy it verified is removed, the installed binary untouched).
// Other - newer - bytes still stage the replacement candidate for install.
func TestSameBytesFromDoesNotStageACarrierGeneration(t *testing.T) {
	h := setup(t, oldVersion)
	dir := filepath.Dir(h.binary)

	h.reports(oldVersion) // the supplied build reports the running version: same bytes
	staged, err := New(h.deps).stageSupplied(context.Background(), suppliedFile(t, "old binary"), false, dir)
	if !errors.Is(err, ErrNotNewer) {
		t.Fatalf("same bytes: err = %v, want ErrNotNewer", err)
	}
	if staged != (candidate{}) {
		t.Fatalf("same bytes staged a candidate: %+v", staged)
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(h.binary) {
		t.Fatalf("same bytes left a staged copy in the install directory: %v, %v", entries, readErr)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("same bytes replaced the installed binary: %q", got)
	}

	h.reports(newVersion) // other bytes (a newer build) still stage the replacement
	staged, err = New(h.deps).stageSupplied(context.Background(), suppliedFile(t, "new binary bytes"), false, dir)
	if err != nil {
		t.Fatalf("other bytes: %v", err)
	}
	if staged.version != newVersion || staged.staged == "" || staged.sha256 == "" {
		t.Fatalf("other bytes staged %+v", staged)
	}
	t.Cleanup(func() { os.Remove(staged.staged) })
	if got := h.read(staged.staged); got != "new binary bytes" {
		t.Fatalf("staged candidate = %q", got)
	}
	if got := h.read(h.binary); got != "old binary" {
		t.Fatalf("staging replaced the installed binary before install: %q", got)
	}
}
