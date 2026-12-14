//go:build linux

package localapi

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// Run as root (paperboatd, rootupdate's busy check), CheckListener expects the login user named in root/install.json:
// with no readable record, or a record naming another account, a listener of another account (nobody) is refused;
// with that account recorded it is accepted.
func TestRootCheckListenerExpectsTheRecordedLoginUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the root branch reads root/install.json and runs a listener as another uid")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 runs the other account's listener:", err)
	}
	account, err := user.Lookup("nobody") // a real account: peer credentials name an account that exists
	if err != nil {
		t.Skip("no nobody account:", err)
	}
	uid, _ := strconv.Atoi(account.Uid)
	gid, _ := strconv.Atoi(account.Gid)
	t.Setenv(localtestroot.EnvName, t.TempDir())
	dir, err := os.MkdirTemp("", "pb-listener-") // directly in /tmp: nobody cannot enter t.TempDir()'s 0700 parent
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "work.sock")
	listener := exec.Command(python, "-c", "import socket,sys,time\ns=socket.socket(socket.AF_UNIX)\ns.bind(sys.argv[1])\ns.listen(8)\ntime.sleep(60)", socket)
	listener.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	if err := listener.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Process.Kill(); _ = listener.Wait() })
	for deadline := time.Now().Add(10 * time.Second); ; <-time.After(20 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the other account's listener did not start")
		}
	}
	check := func() error {
		connection, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close()
		return CheckListener(connection)
	}
	if err := check(); !errors.Is(err, ErrPermission) {
		t.Fatalf("no install record: %v, want ErrPermission", err)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteInstall(statedir.Install{LoginUser: "bob", UID: uid + 1, GID: gid, Home: "/home/bob"}); err != nil {
		t.Fatal(err)
	}
	if err := check(); !errors.Is(err, ErrPermission) {
		t.Fatalf("a record naming another account: %v, want ErrPermission", err)
	}
	if err := statedir.WriteInstall(statedir.Install{LoginUser: "nobody", UID: uid, GID: gid, Home: "/nonexistent"}); err != nil {
		t.Fatal(err)
	}
	if record, err := statedir.ReadInstall(); err != nil || record.UID != uid {
		t.Fatalf("the install record does not read back: %+v, %v", record, err)
	}
	if err := check(); err != nil {
		t.Fatalf("the recorded login user's listener was refused: %v", err)
	}
}
