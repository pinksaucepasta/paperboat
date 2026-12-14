//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The work socket and the local API state come from the one state layout, not from HOME or XDG variables.
func TestResolvePathsUsesTheStateLayout(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("checks a login user's resolution")
	}
	dir := localAPITestDir(t)
	t.Setenv(localtestroot.EnvName, dir)
	t.Setenv("HOME", filepath.Join(dir, "home"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "xdg"))
	paths, err := ResolvePaths(func(string) string { return "" }, "/ignored", os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	wantState := filepath.Join(statedir.RuntimeDir(), "daemon")
	if paths.StateRoot != wantState || paths.SocketPath != statedir.WorkSocket() || paths.RuntimeRoot != filepath.Dir(statedir.WorkSocket()) || paths.LockPath != filepath.Join(wantState, "daemon.lock") {
		t.Fatalf("paths=%#v", paths)
	}
	if info, err := os.Stat(paths.StateRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("state root %s: %v %v", paths.StateRoot, info, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "xdg")); !os.IsNotExist(err) {
		t.Fatal("an XDG directory was created")
	}
}

// PAPERBOAT_RUNTIME_STATE_ROOT moves the layout for a login user's tools and tests.
func TestResolvePathsRuntimeRootOverride(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the override")
	}
	root := localAPITestDir(t)
	paths, err := ResolvePaths(func(key string) string {
		if key == "PAPERBOAT_RUNTIME_STATE_ROOT" {
			return root
		}
		return ""
	}, "", os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	if paths.StateRoot != filepath.Join(root, "daemon") || paths.SocketPath != filepath.Join(root, "run", "pb.sock") {
		t.Fatalf("paths=%#v", paths)
	}
	for _, path := range []string{paths.StateRoot, paths.RuntimeRoot} {
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v %v", path, info, err)
		}
	}
}

// The work socket admits the login user and root, nobody else.
func TestWorkPeerAllowedRootAndOwnerOnly(t *testing.T) {
	config := ServerConfig{OwnerUID: 1000, OwnerGID: 1000}
	for _, c := range []struct {
		uid     int
		allowed bool
	}{{1000, true}, {0, true}, {1001, false}, {-1, false}, {65534, false}} {
		if got := defaultReadAuthorizer(config)(Peer{UID: c.uid, GID: c.uid, PID: 1}); got != c.allowed {
			t.Errorf("uid %d allowed=%v, want %v", c.uid, got, c.allowed)
		}
	}
}
