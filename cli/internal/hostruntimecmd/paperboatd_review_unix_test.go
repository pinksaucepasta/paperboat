//go:build linux || darwin

package hostruntimecmd

import (
	"context"
	"errors"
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

// chownFileAt decides on the fd it opened: a hard-linked file and a FIFO are left alone (and never block),
// a plain file is changed.
func TestChownFileAtActsOnTheOpenedFile(t *testing.T) {
	directory := t.TempDir()
	plain, linked := filepath.Join(directory, "plain"), filepath.Join(directory, "linked")
	for _, path := range []string{plain, linked} {
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(linked, filepath.Join(directory, "second-name")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(directory, "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirfd, err := syscall.Open(directory, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(dirfd)
	uid, gid := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		uid, gid = 4242, 4242
	}
	for _, name := range []string{"plain", "linked", "fifo"} {
		if err := chownFileAt(dirfd, name, uid, gid); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	owner := func(path string) int {
		var stat syscall.Stat_t
		if err := syscall.Lstat(path, &stat); err != nil {
			t.Fatal(err)
		}
		return int(stat.Uid)
	}
	if owner(plain) != uid {
		t.Fatalf("plain owner %d, want %d", owner(plain), uid)
	}
	if os.Geteuid() == 0 && owner(linked) == uid {
		t.Fatal("a hard-linked file was handed over")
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
