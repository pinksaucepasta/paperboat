//go:build linux || darwin

package statedir

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// macOS's /var/run (RunDir) is reached through the /var link: each directory is checked where it resolves. A parent
// link is followed, the directory itself is owned and moded there, another account's directory there is refused
// and a link in a directory's own place is refused.
func TestInstallDirectoryReachedThroughALinkIsCheckedWhereItResolves(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(top, 0o755); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(top, "private", "var")
	if err := os.MkdirAll(private, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(private, filepath.Join(top, "var")); err != nil {
		t.Fatal(err)
	}
	record := Install{LoginUser: "someone", UID: 4242, GID: 4243}
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
		record = selfRecord()
	}
	t.Cleanup(SetBaseForTest(filepath.Join(top, "var", "lib", "paperboat"), filepath.Join(top, "var", "run", "paperboat")))
	if err := Ensure(record); err != nil {
		t.Fatalf("a state directory below a link refused: %v", err)
	}
	resolvedRoot := filepath.Join(private, "lib", "paperboat", "root")
	resolvedUser := filepath.Join(private, "run", "paperboat", "user")
	for path, want := range map[string]os.FileMode{resolvedRoot: 0o700, resolvedUser: 0o700} {
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() || info.Mode().Perm() != want {
			t.Fatalf("%s where the link resolves: %v %v", path, info, err)
		}
		if path == resolvedUser && int(info.Sys().(*syscall.Stat_t).Uid) != record.UID {
			t.Fatalf("%s owned by %d, want %d", path, info.Sys().(*syscall.Stat_t).Uid, record.UID)
		}
	}
	// Opened to others where it resolves: its mode is set back on the opened directory (Ensure's repair).
	if err := os.Chmod(resolvedRoot, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(record); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(resolvedRoot); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("root/ left open to others through the link: %v %v", info, err)
	}
	// A link in the place of the directory itself is not followed, even below a followed parent link.
	elsewhere := t.TempDir()
	if err := os.Remove(resolvedUser); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, resolvedUser); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(record); err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("a link in place of run/user followed: %v", err)
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("Ensure wrote through the link: %v", entries)
	}
	if os.Geteuid() != 0 {
		return // only root can leave a directory owned by another account
	}
	if err := os.Remove(resolvedUser); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(resolvedUser, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(resolvedUser, 5555, 5555); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(record); err == nil || !strings.Contains(err.Error(), "another account") {
		t.Fatalf("another account's directory accepted through a link: %v", err)
	}
	if info, err := os.Lstat(resolvedUser); err != nil || info.Sys().(*syscall.Stat_t).Uid != 5555 {
		t.Fatalf("another account's directory re-owned: %v", err)
	}
}
