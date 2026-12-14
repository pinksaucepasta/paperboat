//go:build !windows

package supportbundle

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteParentSyncFailureRetainsPublishedOutputAndCleansTemporary(t *testing.T) {
	t.Parallel()

	directory := realTempDir(t)
	output := filepath.Join(directory, "support-bundle.json")
	builder := mustBuilder(t)
	preview, err := builder.Preview(t.Context())
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	builder.syncParent = func(parent string) error {
		if parent != directory {
			t.Fatalf("sync parent = %q, want %q", parent, directory)
		}
		return errors.New("injected directory sync failure")
	}
	if _, err := builder.Write(t.Context(), preview, output); errorCode(err) != ErrorWriteFailed {
		t.Fatalf("Write error = %v", err)
	}
	written, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(written) != string(previewBytes(preview)) {
		t.Fatal("published output changed after directory sync failure")
	}
	assertNoTemporaryFiles(t, directory)
}

func TestWritePinsVerifiedParentAcrossAdversarialSwap(t *testing.T) {
	t.Parallel()

	directory := realTempDir(t)
	originalParent := filepath.Join(directory, "original")
	movedParent := filepath.Join(directory, "moved")
	attackerParent := filepath.Join(directory, "attacker")
	if err := os.Mkdir(originalParent, 0o700); err != nil {
		t.Fatalf("Mkdir original: %v", err)
	}
	if err := os.Mkdir(attackerParent, 0o700); err != nil {
		t.Fatalf("Mkdir attacker: %v", err)
	}

	output := filepath.Join(originalParent, "support-bundle.json")
	builder := mustBuilder(t)
	preview, err := builder.Preview(t.Context())
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	builder.beforePublish = func(string) error {
		if err := os.Rename(originalParent, movedParent); err != nil {
			return err
		}
		return os.Symlink(attackerParent, originalParent)
	}
	if _, err := builder.Write(t.Context(), preview, output); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(attackerParent, "support-bundle.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("bundle published through swapped parent: %v", err)
	}
	written, err := os.ReadFile(filepath.Join(movedParent, "support-bundle.json"))
	if err != nil || string(written) != string(previewBytes(preview)) {
		t.Fatalf("pinned-parent output = %q, %v", written, err)
	}
	assertNoTemporaryFiles(t, movedParent)
}

// A bundle path through a system link works: on macOS /tmp is root's link to private/tmp in root's / (on Linux /tmp
// is a folder, so the same path checks the plain walk). A link an ordinary user made is still refused, and the
// error names it. Mutation that fails it: openOutputParent refusing every link (macOS: /tmp is invalid_output), or
// systemLinkTarget dropping its owner checks (the user's link is followed).
func TestWriteFollowsSystemLinksOnlyAndNamesTheRefusedPath(t *testing.T) {
	directory, err := os.MkdirTemp("/tmp", "pb-support-bundle-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	builder := mustBuilder(t)
	preview, err := builder.Preview(t.Context())
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	output := filepath.Join(directory, "support-bundle.json")
	if _, err := builder.Write(t.Context(), preview, output); err != nil {
		t.Fatalf("Write %s: %v", output, err)
	}
	if written, err := os.ReadFile(output); err != nil || string(written) != string(previewBytes(preview)) {
		t.Fatalf("written bundle = %q, %v", written, err)
	}

	target := filepath.Join(directory, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(directory, "linked")
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	refused := filepath.Join(linked, "support-bundle.json")
	_, err = builder.Write(t.Context(), preview, refused)
	if errorCode(err) != ErrorInvalidOutput || !strings.Contains(err.Error(), linked) || !strings.Contains(err.Error(), "an ordinary user could create or replace") {
		t.Fatalf("Write through a user's link = %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "support-bundle.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output escaped through the user's link: %v", err)
	}
}
