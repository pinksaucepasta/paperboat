//go:build darwin

package machineguard

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

// This exercises the complete native bind path, not just rejection predicates: a valid socket binds the exact
// address and its descriptor moves into the listener; a second bind of that address is ErrPortInUse and its
// descriptor is closed. The fixture owns only a temporary loopback alias and does not alter PF policy.
func TestDarwinSocketBindAndConflict(t *testing.T) {
	if os.Getenv("PAPERBOAT_GUARD_DARWIN_TEST") != "1" || os.Geteuid() != 0 {
		t.Skip("requires authorized Darwin loopback qualification")
	}
	const host = "127.100.253.72"
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	existed := false
	for _, address := range addresses {
		ip, _, e := net.ParseCIDR(address.String())
		if e == nil && ip.String() == host {
			existed = true
		}
	}
	if !existed {
		// This standalone socket test has no guard alias journal. Create only
		// its own alias directly, without touching global guard/PF state.
		if out, aliasErr := exec.CommandContext(t.Context(), "/sbin/ifconfig", "lo0", "alias", host, "255.255.255.255").CombinedOutput(); aliasErr != nil {
			t.Fatalf("create owned loopback alias: %v %s", aliasErr, out)
		}
		defer func() {
			if out, e := exec.Command("/sbin/ifconfig", "lo0", "-alias", host).CombinedOutput(); e != nil {
				t.Errorf("remove owned alias: %v %s", e, out)
			}
		}()
	}
	probe, err := net.Listen("tcp4", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	address := fmt.Sprintf("%s:%d", host, port)
	makeSocket := func() int {
		fd, e := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, unix.IPPROTO_TCP)
		if e != nil {
			t.Fatal(e)
		}
		return fd
	}
	fd := makeSocket()
	listener, err := bindDarwinSocket(t.Context(), fd, unix.SOCK_STREAM, address, "127.100.0.0/16")
	if err != nil {
		t.Fatal("valid unbound TCP socket rejected", err)
	}
	defer listener.Close()
	if listener.Addr().String() != address {
		t.Fatalf("bound unexpected address %s", listener.Addr())
	}
	if _, err = unix.Getsockname(fd); !errors.Is(err, unix.EBADF) {
		t.Fatal("original descriptor leaked", err)
	}
	conflicting := makeSocket()
	other, err := bindDarwinSocket(t.Context(), conflicting, unix.SOCK_STREAM, address, "127.100.0.0/16")
	if other != nil {
		other.Close()
		t.Fatal("occupied listener accepted")
	}
	if !errors.Is(err, ErrPortInUse) {
		t.Fatalf("occupied bind classification: %v", err)
	}
	if _, err = unix.Getsockname(conflicting); !errors.Is(err, unix.EBADF) {
		t.Fatal("failed bind descriptor leaked", err)
	}
}
