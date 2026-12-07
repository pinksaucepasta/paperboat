//go:build darwin || linux

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// pb uninstall failed with purge_uninstall_files_failed (errno 39, ENOTEMPTY) on every machine whose hostd had
// stopped: hostd writes its goodbye marker into its state directory when it stops (uninstall stops it first), and
// `pb service stop` parks it with owner-stopped, but uninstall removed only fence.json and then the directory.
func TestRemoveInstalledFilesRemovesHostdStateWithItsStopMarkers(t *testing.T) {
	root, state := filepath.Join(t.TempDir(), "install"), filepath.Join(t.TempDir(), "state")
	for _, directory := range []string{root, filepath.Join(state, "hostd")} {
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"fence.json", hostdproto.GoodbyeFile, hostdproto.OwnerStoppedFile} {
		if err := os.WriteFile(filepath.Join(state, "hostd", name), []byte("owned"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	paths := installPaths{root: root, installerState: state, runtimeState: state, worker: filepath.Join(root, "pb"), metadata: filepath.Join(state, "install-metadata.json")}
	if err := removeInstalledFiles(context.Background(), paths, os.Getuid()); err != nil {
		t.Fatalf("uninstall of a stopped hostd's files failed: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(state, "hostd")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("hostd state directory retained: %v", err)
	}
}
