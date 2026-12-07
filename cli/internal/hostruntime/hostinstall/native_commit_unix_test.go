//go:build darwin || linux

package hostinstall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/updated"
)

func TestNativeCommitRetainsRollbackUntilMetadataCommit(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected install transaction requires root")
	}
	root := t.TempDir()
	paths := installPaths{worker: filepath.Join(root, "pb"), workerRollback: filepath.Join(root, "rollback"), workerNext: filepath.Join(root, "next"), metadata: filepath.Join(root, "metadata"), journal: filepath.Join(root, "journal"), updateState: filepath.Join(root, "updates"), runtimeState: filepath.Join(root, "runtime")}
	for path, body := range map[string]string{paths.worker: "new bytes", paths.workerRollback: "old bytes", paths.metadata: "old protected metadata"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := installsource.Source{Version: "custom"}
	journal, err := newInstallJournal(paths, source)
	if err != nil {
		t.Fatal(err)
	}
	journal.Stage = "services_started"
	if err = writeJournal(paths.journal, journal); err != nil {
		t.Fatal(err)
	}
	if err = writeInstallMetadata(paths.metadata, Request{Source: source}); err != nil {
		t.Fatal(err)
	}
	// A later commit failure must restore both binary and protected declaration.
	if err = rollbackFiles(paths, journal); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{paths.worker: "old bytes", paths.metadata: "old protected metadata"} {
		got, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(got, []byte(want)) {
			t.Fatalf("rollback did not restore %s: %v", filepath.Base(path), err)
		}
	}
}

// Both supplied (already locked) and ordinary native commits must persist the
// candidate identity and retire pending installation state before reporting success.
func TestNativeCommitFinishesWithExistingUpdateState(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected install transaction requires root")
	}
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("nativeLockHeld=%t", held), func(t *testing.T) {
			root := t.TempDir()
			paths := installPaths{worker: filepath.Join(root, "pb"), workerRollback: filepath.Join(root, "rollback"), workerNext: filepath.Join(root, "next"), metadata: filepath.Join(root, "metadata"), journal: filepath.Join(root, "journal"), updateState: filepath.Join(root, "updates"), runtimeState: filepath.Join(root, "runtime")}
			for path, body := range map[string]string{paths.worker: "new bytes", paths.workerRollback: "old bytes", paths.metadata: "old metadata"} {
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(paths.updateState, 0700); err != nil {
				t.Fatal(err)
			}
			lock, err := updated.LockUnixNativeInstall(context.Background(), paths.updateState)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := updated.PrepareUnixNativeInstall(paths.updateState); err != nil {
				t.Fatal(err)
			}
			if !held {
				if err := lock.Close(); err != nil {
					t.Fatal(err)
				}
			}
			source := generationRequest("a").Source
			request := Request{Schema: SchemaV1, Source: source, User: "root"}
			journal, err := newInstallJournal(paths, source)
			if err != nil {
				t.Fatal(err)
			}
			journal.Stage = "services_started"
			if err := writeJournal(paths.journal, journal); err != nil {
				t.Fatal(err)
			}
			if err := commitPreparedInstallationLocked(context.Background(), request, paths, held); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(paths.metadata)
			if err != nil {
				t.Fatal(err)
			}
			var persisted Request
			if err := json.Unmarshal(body, &persisted); err != nil || persisted.Schema != SchemaV1 || persisted.Source != source {
				t.Fatalf("candidate metadata not committed: %v", err)
			}
			for _, path := range []string{paths.journal, paths.workerRollback, filepath.Join(paths.updateState, "native-install.json")} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("pending state retained at %s: %v", filepath.Base(path), err)
				}
			}
			// The committed install keeps no image of another version.
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if body, _ := os.ReadFile(filepath.Join(root, entry.Name())); string(body) == "old bytes" {
					t.Fatalf("commit kept the previous image at %s", entry.Name())
				}
			}
		})
	}
}

// rootOwnedTempDir is a temporary directory whose every ancestor is root-owned and not a link, which is what creating
// the update-state directory demands: macOS's per-user temp directory (/var/folders, a link into a user-owned tree)
// is not such a place, /private/var/tmp is.
func rootOwnedTempDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" {
		return t.TempDir()
	}
	root, err := os.MkdirTemp("/private/var/tmp", "pb-commit-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

// A commit with no update state yet still takes the activation lock; the lock creates the state directory, so the
// directory existing afterwards shows the commit did not run lock-free.
func TestNativeCommitLocksEvenWithoutUpdateState(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected install transaction requires root")
	}
	root := rootOwnedTempDir(t)
	paths := installPaths{worker: filepath.Join(root, "pb"), workerRollback: filepath.Join(root, "rollback"), workerNext: filepath.Join(root, "next"), metadata: filepath.Join(root, "metadata"), journal: filepath.Join(root, "journal"), updateState: filepath.Join(root, "updates"), runtimeState: filepath.Join(root, "runtime")}
	for path, body := range map[string]string{paths.worker: "new bytes", paths.metadata: "old metadata"} {
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	source := generationRequest("a").Source
	journal, err := newInstallJournal(paths, source)
	if err != nil {
		t.Fatal(err)
	}
	journal.Stage = "services_started"
	if err := writeJournal(paths.journal, journal); err != nil {
		t.Fatal(err)
	}
	if err := commitPreparedInstallationLocked(context.Background(), Request{Schema: SchemaV1, Source: source, User: "root"}, paths, false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(paths.updateState); err != nil {
		t.Fatalf("the commit ran without the activation lock: %v", err)
	}
}
