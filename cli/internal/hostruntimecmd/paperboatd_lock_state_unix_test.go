//go:build linux || darwin

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// After a reset removed the state directory, the one-per-machine lock recreates it and a private lock file. A link
// in the lock's place is never followed: the lock is refused and the file it points at is not re-moded.
func TestPaperboatdLockRecreatesResetStateWithoutFollowingALink(t *testing.T) {
	old := paperboatdLockPath
	t.Cleanup(func() { paperboatdLockPath = old })
	base := t.TempDir()
	path := filepath.Join(base, "reset", "paperboatd.lock")
	paperboatdLockPath = func() string { return path }

	lock, held, err := lockPaperboatd()
	if err != nil || !held {
		t.Fatalf("reset lock state not recreated: held=%v err=%v", held, err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		t.Fatalf("recreated lock is not this account's private file: %v %v", info, err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(base, "outside")
	if err := os.WriteFile(outside, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	if lock, held, err := lockPaperboatd(); err == nil || held {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("a link in place of the lock was followed: held=%v err=%v", held, err)
	}
	if info, err := os.Lstat(outside); err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("the link's target was changed: %v %v", info, err)
	}
}
