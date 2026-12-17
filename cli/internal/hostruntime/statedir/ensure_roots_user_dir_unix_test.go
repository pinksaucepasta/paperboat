//go:build linux || darwin

package statedir

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A root shell's `pb config set` before any install writes Base()/user/config/config.json as root (config.Save makes
// the folders 0700). A later install for another account handed user/ over with root's config/ inside, which that
// account could not read: install and every pb command then failed with "config file could not be read".
func TestEnsureRemovesRootsUserDirBeforeALoginUserGetsIt(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	rootConfig := func() string {
		t.Helper()
		path := filepath.Join(ConfigDir(), "config.json")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	rootConfig()
	record := Install{LoginUser: "someone", UID: 4242, GID: 4243}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(UserDir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("root's files stayed in the login user's user/: %v", entries)
	}
	info, err := os.Lstat(UserDir())
	if err != nil {
		t.Fatal(err)
	}
	if stat := info.Sys().(*syscall.Stat_t); stat.Uid != 4242 || stat.Gid != 4243 {
		t.Fatalf("user/ owned by %d:%d", stat.Uid, stat.Gid)
	}

	// The login user's own user/ is kept at every later start.
	kept := filepath.Join(UserDir(), "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(kept); err != nil {
		t.Fatalf("the login user's own state was removed: %v", err)
	}

	// Root as the login user keeps the state it made before the install (a machine of its own: no earlier login user).
	t.Cleanup(setBaseForTest(filepath.Join(dir, "root-state"), filepath.Join(dir, "root-run")))
	path := rootConfig()
	if err := Ensure(Install{LoginUser: "root", UID: 0, GID: 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("root's own config was removed although root is the login user: %v", err)
	}
}
