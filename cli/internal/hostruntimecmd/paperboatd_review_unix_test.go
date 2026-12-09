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
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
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

// Set-user parks the old account's user/ under root/ (root-only 0700, unreachable for every login user, contents
// untouched) and the new account gets a fresh, empty 0700 user/ of its own; no inode of the old tree is handed over.
func TestParkUserDirLeavesTheOldTreeUnreachable(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: parked trees live in root's root/")
	}
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	platform := &unixPlatform{root: true, stderr: io.Discard}
	alice := statedir.Install{LoginUser: "alice", UID: 4242, GID: 4242, Home: "/home/alice"}
	bob := statedir.Install{LoginUser: "bob", UID: 4343, GID: 4343, Home: "/home/bob"}
	if err := platform.PrepareDirs(alice); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(statedir.UserDir(), "identity")
	if err := os.WriteFile(secret, []byte("alice's key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(secret, alice.UID, alice.GID); err != nil {
		t.Fatal(err)
	}
	if err := platform.ParkUserDir(alice); err != nil {
		t.Fatal(err)
	}
	if err := platform.PrepareDirs(bob); err != nil {
		t.Fatal(err)
	}
	var stat syscall.Stat_t
	if err := syscall.Lstat(statedir.UserDir(), &stat); err != nil || int(stat.Uid) != bob.UID || stat.Mode&0o777 != 0o700 {
		t.Fatalf("fresh user/: uid %d mode %o, %v", stat.Uid, stat.Mode&0o777, err)
	}
	if entries, _ := os.ReadDir(statedir.UserDir()); len(entries) != 0 {
		t.Fatalf("the new account's user/ is not empty: %v", entries)
	}
	parked, _ := filepath.Glob(filepath.Join(statedir.RootDir(), "previous-users", "*-uid4242", "identity"))
	if len(parked) != 1 {
		t.Fatalf("the old tree was not parked: %v", parked)
	}
	if err := syscall.Lstat(parked[0], &stat); err != nil || int(stat.Uid) != alice.UID {
		t.Fatalf("a parked file changed owner: uid %d, %v", stat.Uid, err)
	}
	if err := syscall.Lstat(filepath.Join(statedir.RootDir(), "previous-users"), &stat); err != nil || stat.Uid != 0 || stat.Mode&0o777 != 0o700 {
		t.Fatalf("previous-users: uid %d mode %o, %v", stat.Uid, stat.Mode&0o777, err)
	}
}
