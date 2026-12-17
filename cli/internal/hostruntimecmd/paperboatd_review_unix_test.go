//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostservice"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// Stop ends the host child's whole process group: a sub-process it started (a worker) must not outlive it and
// keep files open into user/ past a set-user.
func TestHostStopEndsTheProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "worker.pid")
	command := exec.Command("/bin/sh", "-c", `sleep 300 & echo $! > "$0"; wait`, pidFile)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	parent, child, err := hostservice.NewChannel()
	if err != nil {
		t.Fatal(err)
	}
	child.Close()
	host := &unixHost{command: command, channel: parent, ready: make(chan struct{}), done: make(chan struct{})}
	go func() { _ = command.Wait(); close(host.done) }()
	var worker int
	for deadline := time.Now().Add(5 * time.Second); worker == 0 && time.Now().Before(deadline); <-time.After(10 * time.Millisecond) {
		body, _ := os.ReadFile(pidFile)
		worker, _ = strconv.Atoi(strings.TrimSpace(string(body)))
	}
	if worker == 0 {
		t.Fatal("the worker did not start")
	}
	if err := host.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(worker, 0); err != syscall.ESRCH {
		t.Fatalf("the worker %d outlived Stop: %v", worker, err)
	}
}

// R2: without its admin socket paperboatd exits 78 before it starts any child (the service manager retries).
func TestRunPaperboatdExitsWithoutTheAdminSocket(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
	t.Setenv(localtestroot.EnvName, t.TempDir())
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = 4242, 4242 // a record naming root is refused earlier, for another reason
	}
	if err := statedir.WriteInstall(statedir.Install{LoginUser: "alice", UID: uid, GID: gid, Home: t.TempDir(), ControlURL: "https://control.example.test"}); err != nil {
		t.Fatal(err)
	}
	old := listenAdmin
	t.Cleanup(func() { listenAdmin = old })
	listened := false
	listenAdmin = func() (net.Listener, error) { listened = true; return nil, errors.New("address in use") }
	platform := &fakePlatform{}
	if code := RunPaperboatd(context.Background(), platform); code != paperboatdExitConfig {
		t.Fatalf("exit %d, want %d", code, paperboatdExitConfig)
	}
	if !listened {
		t.Fatal("paperboatd exited before it tried the admin socket")
	}
	if calls, hosts, _ := platform.snapshot(); len(hosts) != 0 || strings.Contains(strings.Join(calls, ","), "start-sessions") {
		t.Fatalf("children started without the admin socket: %q", calls)
	}
}

// Set-user parks the old account's user/ and RunDir()/user in root-only directories (contents untouched) and the
// new account gets fresh, empty 0700 ones: no inode of the old trees is handed over, and a socket the old account
// still listens on at the work socket's path is out of reach (it would otherwise get the new account's requests).
func TestParkUserDirLeavesTheOldTreeUnreachable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: parked trees live in root-only directories")
	}
	t.Setenv(localtestroot.EnvName, t.TempDir())
	platform := &unixPlatform{root: true, stderr: io.Discard}
	alice := statedir.Install{LoginUser: "alice", UID: 4242, GID: 4242, Home: "/home/alice"}
	bob := statedir.Install{LoginUser: "bob", UID: 4343, GID: 4343, Home: "/home/bob"}
	if err := platform.PrepareDirs(alice); err != nil {
		t.Fatal(err)
	}
	ownedFile(t, filepath.Join(statedir.UserDir(), "identity"), alice)
	squat, err := net.Listen("unix", statedir.WorkSocket()) // the old account's own listener, outside any child
	if err != nil {
		t.Fatal(err)
	}
	defer squat.Close()
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	for _, dir := range userDirs() {
		if _, err := os.Lstat(dir.path); !os.IsNotExist(err) {
			t.Fatalf("set-user left %s in place: %v", dir.path, err)
		}
	}
	// The new record could not be written: the trees go back, and the retry parks them again, never deleting them.
	if err := platform.RestoreUserDir(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(statedir.UserDir(), "identity")); err != nil || string(data) != "secret" {
		t.Fatalf("alice's identity after the restore: %q, %v", data, err)
	}
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	if err := platform.PrepareDirs(bob); err != nil {
		t.Fatal(err)
	}
	for _, dir := range userDirs() {
		assertDir(t, dir.path, bob.UID, 0o700)
		if entries, _ := os.ReadDir(dir.path); len(entries) != 0 {
			t.Fatalf("the new account's %s is not empty: %v", dir.path, entries)
		}
		assertDir(t, dir.parking, 0, 0o700)
	}
	if connection, err := net.Dial("unix", statedir.WorkSocket()); err == nil {
		connection.Close()
		t.Fatal("the old account's listener still answers at the work socket's path")
	}
	parked := filepath.Join(statedir.RootDir(), "parked", "user", "identity")
	var stat syscall.Stat_t
	if err := syscall.Lstat(parked, &stat); err != nil || int(stat.Uid) != alice.UID {
		t.Fatalf("the parked file changed owner or is gone: uid %d, %v", stat.Uid, err)
	}
	// Only the latest parked tree is kept: parking bob's replaces alice's.
	ownedFile(t, filepath.Join(statedir.UserDir(), "bob-identity"), bob)
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(statedir.RootDir(), "parked", "user")); len(entries) != 1 || entries[0].Name() != "bob-identity" {
		t.Fatalf("parked trees: %v, want only bob's", entries)
	}
	if old, _ := filepath.Glob(filepath.Join(statedir.RootDir(), "parked", "old-*")); len(old) != 0 {
		t.Fatalf("earlier parked trees left: %v", old)
	}
	// A parked tree the old account made too deep to remove (or keeps growing) never blocks the next set-user: it
	// is moved aside and left for later.
	if err := platform.PrepareDirs(bob); err != nil {
		t.Fatal(err)
	}
	deep := statedir.UserDir()
	for range 70 {
		deep = filepath.Join(deep, "d")
	}
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	if err := platform.PrepareDirs(bob); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(); err != nil {
		t.Fatalf("a deep parked tree blocked set-user: %v", err)
	}
	if old, _ := filepath.Glob(filepath.Join(statedir.RootDir(), "parked", "old-*")); len(old) != 1 {
		t.Fatalf("the deep tree should stay aside as old-*: %v", old)
	}
	// A crash between parking and the record write in the old order left user/ owned by alice under bob's record:
	// PrepareDirs parks it instead of adopting it.
	if err := os.Mkdir(statedir.UserDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(statedir.UserDir(), alice.UID, alice.GID); err != nil {
		t.Fatal(err)
	}
	ownedFile(t, filepath.Join(statedir.UserDir(), "identity"), alice)
	if err := platform.PrepareDirs(bob); err != nil {
		t.Fatal(err)
	}
	assertDir(t, statedir.UserDir(), bob.UID, 0o700)
	if entries, _ := os.ReadDir(statedir.UserDir()); len(entries) != 0 {
		t.Fatalf("PrepareDirs adopted another account's tree: %v", entries)
	}
}

func ownedFile(t *testing.T, path string, owner statedir.Install) {
	t.Helper()
	if err := os.WriteFile(path, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(path, owner.UID, owner.GID); err != nil {
		t.Fatal(err)
	}
}

func assertDir(t *testing.T, path string, uid int, mode uint32) {
	t.Helper()
	var stat syscall.Stat_t
	if err := syscall.Lstat(path, &stat); err != nil || int(stat.Uid) != uid || uint32(stat.Mode)&0o777 != mode {
		t.Fatalf("%s: uid %d mode %o (%v), want uid %d mode %o", path, stat.Uid, uint32(stat.Mode)&0o777, err, uid, mode)
	}
}

// A container's first start that is refused (no enrollment credential) leaves nothing behind: before, it left an
// install record naming the starting account (root) as the computer's login user and a user/ tree it owned, and
// the operator gate then refused every other account ("used by root", or "cannot check which account...").
func TestRefusedContainerFirstStartLeavesNoInstallBehind(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Setenv(usermode.Env, "1")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(home, "run"))
	t.Setenv(ControlURLEnv, "https://example.test")
	t.Setenv("PAPERBOAT_ENROLLMENT_CREDENTIAL", "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	platform := newUnixPlatform(os.Args[0], os.Geteuid() == 0, true, io.Discard, io.Discard)
	if code := RunPaperboatd(context.Background(), platform); code != paperboatdExitConfig {
		t.Fatalf("exit %d, want %d", code, paperboatdExitConfig)
	}
	for _, path := range []string{statedir.InstallFile(), statedir.UserDir(), statedir.RootDir()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s survived the refused first start: %v", path, err)
		}
	}
}

// Stop sends SIGTERM to the host child alone: its worker is stopped by the child (after the goodbye marker `pb
// service stop` leaves for the worker's last observation), never by a group SIGTERM racing it. The group is only
// killed once the child is gone.
func TestHostStopSignalsTheChildNotItsGroup(t *testing.T) {
	dir := t.TempDir()
	termed, ready := filepath.Join(dir, "worker-got-term"), filepath.Join(dir, "worker-ready")
	// The leader takes a second to leave on SIGTERM; its background worker records any SIGTERM it gets.
	script := `trap 'sleep 1; exit 0' TERM; ( trap 'echo x > "$0"' TERM; echo ok > "$1"; while :; do sleep 0.05; done ) & wait`
	command := exec.Command("/bin/sh", "-c", script, termed, ready)
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	parent, child, err := hostservice.NewChannel()
	if err != nil {
		t.Fatal(err)
	}
	child.Close()
	host := &unixHost{command: command, channel: parent, ready: make(chan struct{}), done: make(chan struct{})}
	go func() { _ = command.Wait(); close(host.done) }()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); <-time.After(10 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
	}
	if _, err := os.Stat(ready); err != nil {
		t.Fatal("the worker did not start")
	}
	if err := host.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(termed); err == nil {
		t.Fatal("the worker got the group SIGTERM; only the host child may")
	}
}

// pb set --user root after another account: set-user parks both of the old account's trees (user/ and RunDir()/user),
// so root gets fresh ones and nothing of the old account's is refused as "another account".
func TestSetUserToRootAfterAnotherAccountGetsFreshTrees(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: parked trees live in root-only directories")
	}
	t.Setenv(localtestroot.EnvName, t.TempDir())
	platform := &unixPlatform{root: true, stderr: io.Discard}
	alice := statedir.Install{LoginUser: "alice", UID: 4242, GID: 4242, Home: "/home/alice"}
	root := statedir.Install{LoginUser: "root", UID: 0, GID: 0, Home: "/root"}
	if err := platform.PrepareDirs(alice); err != nil {
		t.Fatal(err)
	}
	ownedFile(t, filepath.Join(statedir.UserDir(), "identity"), alice)
	ownedFile(t, filepath.Join(filepath.Dir(statedir.WorkSocket()), "left"), alice)
	if err := platform.ParkUserDir(); err != nil {
		t.Fatal(err)
	}
	if err := platform.PrepareDirs(root); err != nil {
		t.Fatalf("set-user to root after alice: %v", err)
	}
	for _, dir := range userDirs() {
		assertDir(t, dir.path, 0, 0o700)
		if entries, _ := os.ReadDir(dir.path); len(entries) != 0 {
			t.Fatalf("root's %s holds alice's files: %v", dir.path, entries)
		}
	}
}
