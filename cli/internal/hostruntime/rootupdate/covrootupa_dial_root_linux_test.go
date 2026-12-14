//go:build linux

package rootupdate

import (
	"context"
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
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// Run as root (paperboatd's busy check), dialWork must refuse a work socket
// bound by somebody else (nobody, squatting RunDir()/user): refused with no
// install record and with a record naming another account, accepted only
// when the record names the listener's account.
func TestCovRootUpADialWorkRefusesSquatter(t *testing.T) {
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
	uid, uidErr := strconv.Atoi(account.Uid)
	gid, gidErr := strconv.Atoi(account.Gid)
	if uidErr != nil || gidErr != nil || uid <= 0 {
		t.Skip("nobody account has unusable ids:", account.Uid, account.Gid)
	}
	dir, err := os.MkdirTemp("", "pb-covrootupa-dial-") // directly in /tmp: nobody cannot enter a 0700 parent
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(localtestroot.EnvName, filepath.Clean(dir))
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	// nobody only passes through dir (0755); run/user below gets 0777 for its socket. dir is an ancestor of
	// root/install.json, which ReadInstall refuses when it is open to others (statedir's ancestor walk).
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	socket := statedir.WorkSocket()
	userDir := filepath.Dir(socket)
	if err := os.MkdirAll(userDir, 0o777); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(userDir), userDir} {
		if err := os.Chmod(d, 0o777); err != nil {
			t.Fatal(err)
		}
	}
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
	covRootUpADial := func() (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return dialWork(ctx, "")
	}
	if conn, err := covRootUpADial(); !errors.Is(err, localapi.ErrPermission) || conn != nil {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("no install record: conn=%v err=%v, want a refusal with ErrPermission", conn != nil, err)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.WriteInstall(statedir.Install{LoginUser: "bob", UID: uid + 1, GID: gid, Home: "/home/bob"}); err != nil {
		t.Fatal(err)
	}
	if conn, err := covRootUpADial(); !errors.Is(err, localapi.ErrPermission) || conn != nil {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("a record naming another account: conn=%v err=%v, want a refusal with ErrPermission", conn != nil, err)
	}
	if err := statedir.WriteInstall(statedir.Install{LoginUser: "nobody", UID: uid, GID: gid, Home: "/nonexistent"}); err != nil {
		t.Fatal(err)
	}
	conn, err := covRootUpADial()
	if err != nil {
		t.Fatalf("the recorded login user's listener was refused: %v", err)
	}
	if conn == nil {
		t.Fatal("dialWork returned a nil connection and no error")
	}
	_ = conn.Close()
}
