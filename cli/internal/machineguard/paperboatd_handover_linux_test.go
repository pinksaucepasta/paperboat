//go:build linux

package machineguard

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// systemd hands the stored sockets over inheritable (LISTEN_FDS). paperboatd's first step makes them close-on-exec,
// so no child it starts before the guard (the sessions or host child, as the login user) holds a protected socket;
// the first guard then rebuilds the lease, and only it.
func TestAdoptInheritedTakesTheSocketsBeforeAnyChild(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_ADOPT") == "1" {
		t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid())) // what systemd sets for this process; the socket is fd 3
		t.Setenv("LISTEN_FDS", "1")
		t.Setenv("LISTEN_FDNAMES", os.Getenv("PAPERBOAT_TEST_ADOPT_NAME"))
		AdoptInherited()
		if flags, err := unix.FcntlInt(3, unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			t.Fatalf("the stored socket stays inheritable: flags %d, %v", flags, err)
		}
		if os.Getenv("LISTEN_FDS") != "" || os.Getenv("LISTEN_PID") != "" {
			t.Fatal("LISTEN_FDS is left for the children")
		}
		first, second := &guardServer{leases: map[string]*guardedLease{}}, &guardServer{leases: map[string]*guardedLease{}}
		first.restoreInherited()
		second.restoreInherited()
		if len(first.leases) != 1 || len(second.leases) != 0 {
			t.Fatalf("restored %d then %d leases, want 1 then 0", len(first.leases), len(second.leases))
		}
		return
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	file, err := listener.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	lease := &guardedLease{uid: "1000", ip: "127.0.0.1", port: listener.Addr().(*net.TCPAddr).Port, hostname: "laptop.local.example.test"}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), "PAPERBOAT_TEST_ADOPT=1", "PAPERBOAT_TEST_ADOPT_NAME="+leaseFDName(lease))
	cmd.ExtraFiles = []*os.File{file}
	if output, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(output), "--- PASS: "+t.Name()) {
		t.Fatalf("adopting process: %v\n%s", err, output)
	}
}

// Only paperboatd stopping (its context ended: a restart or an update) leaves a lease's socket to the next process.
// A guard that fails inside a running paperboatd closes it and takes it out of systemd's store, or the next
// paperboatd would inherit a socket no guard serves next to the one the restarted guard bound.
func TestGuardKeepsItsSocketsOnlyWhenPaperboatdStops(t *testing.T) {
	notify := filepath.Join(t.TempDir(), "notify")
	server, err := net.ListenPacket("unixgram", notify)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	t.Setenv("NOTIFY_SOCKET", notify)
	stubApplyPolicy(t, nil)
	previous := shutdownLease
	shutdownLease = func(l net.Listener) error { return l.Close() }
	t.Cleanup(func() { shutdownLease = previous })
	for _, handingOver := range []bool{false, true} {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lease := &guardedLease{uid: "1000", ip: "127.0.0.1", port: listener.Addr().(*net.TCPAddr).Port, hostname: "laptop.local.example.test", listener: listener}
		lease.storedName = len(leaseFDName(lease)) + 1
		g := &guardServer{failures: make(chan error, 1), names: map[controlConn]map[string]string{}, connections: map[controlConn]string{},
			leases: map[string]*guardedLease{"k": lease}, storedNames: lease.storedName, handingOver: handingOver}
		if err := g.closeOwned(); err != nil {
			t.Fatal(err)
		}
		if kept := g.leases["k"] == lease; kept != handingOver {
			t.Fatalf("handing over %v: socket kept %v", handingOver, kept)
		}
		buf := make([]byte, 512)
		_ = server.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		n, _, err := server.ReadFrom(buf)
		removed := err == nil && string(buf[:n]) == "FDSTOREREMOVE=1\nFDNAME="+leaseFDName(lease)
		if removed == handingOver {
			t.Fatalf("handing over %v: removed from the store %v (%q, %v)", handingOver, removed, buf[:n], err)
		}
		listener.Close()
	}
}
