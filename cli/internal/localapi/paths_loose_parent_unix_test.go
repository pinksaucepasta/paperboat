//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"
	"testing"
)

// Restored from main 15fc66e584 paths_unix_test.go TestResolvePathsAcceptsLooseUserParents: how the user set up the
// folders above Paperboat's own (a 0777 parent) never blocks it and is never changed, while Paperboat's own state
// directory is made 0700 and put back to 0700 when loosened later. Main reached the parent through XDG_STATE_HOME;
// the layout is now statedir's, and PAPERBOAT_RUNTIME_STATE_ROOT is the user-chosen parent.
func TestResolvePathsAcceptsLooseUserParents(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the override")
	}
	loose := filepath.Join(localAPITestDir(t), "loose")
	if err := os.Mkdir(loose, 0o777); err != nil || os.Chmod(loose, 0o777) != nil {
		t.Fatal(err)
	}
	environ := func(key string) string {
		if key == "PAPERBOAT_RUNTIME_STATE_ROOT" {
			return loose
		}
		return ""
	}
	paths, err := ResolvePaths(environ, "", os.Geteuid())
	if err != nil {
		t.Fatalf("loose parent refused: %v", err)
	}
	if info, err := os.Stat(paths.StateRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state root %s: %v %v", paths.StateRoot, info, err)
	}
	if info, err := os.Stat(loose); err != nil || info.Mode().Perm() != 0o777 {
		t.Fatalf("the user's directory was changed: %v %v", info, err)
	}
	// Paperboat's own directory loosened afterwards is put back to 0700, not refused.
	if err := os.Chmod(paths.StateRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePaths(environ, "", os.Geteuid()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(paths.StateRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("own directory mode %v %v", info, err)
	}
}
