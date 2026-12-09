//go:build linux

package hostruntimecmd

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A login user's mount is never crossed: a mounted user/ is not moved (set-user says to unmount it first and the
// tree stays as it was), and removing an old parked tree stops at a mount inside it instead of emptying it.
func TestParkingNeverCrossesAMount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to mount")
	}
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	platform := &unixPlatform{root: true, stderr: io.Discard}
	alice := statedir.Install{LoginUser: "alice", UID: 4242, GID: 4242, Home: "/home/alice"}
	if err := platform.PrepareDirs(alice); err != nil {
		t.Fatal(err)
	}
	mount := func(path string) {
		if err := unix.Mount("tmpfs", path, "tmpfs", 0, "size=1m"); err != nil {
			t.Skip("cannot mount tmpfs here:", err)
		}
		t.Cleanup(func() { _ = unix.Unmount(path, unix.MNT_DETACH) })
	}
	mount(statedir.UserDir())
	if err := os.WriteFile(filepath.Join(statedir.UserDir(), "kept"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(); err == nil || !strings.Contains(err.Error(), "unmount "+statedir.UserDir()+" first") {
		t.Fatalf("parking a mounted user/: %v", err)
	}
	if _, err := os.Stat(filepath.Join(statedir.UserDir(), "kept")); err != nil {
		t.Fatalf("the mounted user/ changed: %v", err)
	}
	if err := unix.Unmount(statedir.UserDir(), unix.MNT_DETACH); err != nil {
		t.Fatal(err)
	}
	// A mount inside user/ moves with it; the next park must not empty it while dropping the older parked tree.
	inner := filepath.Join(statedir.UserDir(), "mnt")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	mount(inner)
	if err := os.WriteFile(filepath.Join(inner, "theirs"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(statedir.RootDir(), "parked", "user", "mnt")
	t.Cleanup(func() { _ = unix.Unmount(moved, unix.MNT_DETACH) })
	if err := platform.PrepareDirs(alice); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(); err == nil || !strings.Contains(err.Error(), "unmount it first") {
		t.Fatalf("dropping a parked tree with a mount inside: %v", err)
	}
	if _, err := os.Stat(filepath.Join(moved, "theirs")); err != nil {
		t.Fatalf("a file on the mounted filesystem was removed: %v", err)
	}
}
