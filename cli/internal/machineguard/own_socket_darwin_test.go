//go:build darwin

package machineguard

import (
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The descriptor scan finds this user's client socket by its exact tuple, also after it half-closed, and nothing
// for a tuple no socket has. The pcb list is not consulted: on an affected Mac it does not show the socket.
func TestOwnProcessHasSocketFindsTheExactClientSocket(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root never matches by design (TestOwnProcessHasSocketRefusesForRoot); this runs in the non-root lane")
	}
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		client, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer accepted.Close()
		tuple, err := clientTuple(accepted)
		if err != nil {
			t.Fatal(err)
		}
		if !ownProcessHasSocket(tuple) {
			t.Fatalf("%v: the client socket was not found", tuple)
		}
		if err := client.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, accepted)
		if !ownProcessHasSocket(tuple) {
			t.Fatalf("%v: the half-closed client socket was not found", tuple)
		}
		absent := tuple
		absent.Destination = netip.AddrPortFrom(tuple.Destination.Addr(), tuple.Destination.Port()+1)
		if ownProcessHasSocket(absent) {
			t.Fatalf("%v: matched a socket that does not exist", absent)
		}
	}
}

// The client of a loopback proxy is another process that has sent and half-closed. Under a parent macOS restricts
// (run the test binary from Homebrew's python) the pcb list does not show its socket; the owner is still this user.
func TestConnectionOwnerUIDOfAnotherProcess(t *testing.T) {
	if address := os.Getenv("PAPERBOAT_TEST_OWNER_CLIENT"); address != "" {
		client, err := net.Dial("tcp", address)
		if err != nil {
			os.Exit(2)
		}
		_, _ = client.Write(make([]byte, 280<<10))
		_ = client.(*net.TCPConn).CloseWrite()
		_, _ = io.Copy(io.Discard, client)
		os.Exit(0)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	child := exec.Command(os.Args[0], "-test.run=^TestConnectionOwnerUIDOfAnotherProcess$")
	child.Env = append(os.Environ(), "PAPERBOAT_TEST_OWNER_CLIENT="+listener.Addr().String())
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	_ = listener.(*net.TCPListener).SetDeadline(time.Now().Add(20 * time.Second))
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	uid, err := ConnectionOwnerUID(accepted)
	if err != nil || uid != uint32(os.Geteuid()) {
		t.Fatalf("owner = %d, %v; want %d", uid, err, os.Geteuid())
	}
}

// A socket this process still holds after its connection ended no longer names an owner of the port.
func TestOwnProcessHasSocketRefusesADeadSocketHeldOpen(t *testing.T) {
	for _, reset := range []bool{false, true} {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		client, err := net.Dial("tcp4", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		tuple, err := clientTuple(accepted)
		if err != nil {
			t.Fatal(err)
		}
		if reset {
			_ = accepted.(*net.TCPConn).SetLinger(0)
			_ = accepted.Close()
			_, _ = client.Read(make([]byte, 1))
		} else {
			// The server closes first and the client second: the client ends in LAST_ACK then CLOSED.
			_ = accepted.Close()
			_, _ = client.Read(make([]byte, 1))
			_ = client.(*net.TCPConn).CloseWrite()
		}
		deadline := time.Now().Add(5 * time.Second)
		for ownProcessHasSocket(tuple) {
			if time.Now().After(deadline) {
				t.Fatalf("reset=%v %v: a dead socket still matched", reset, tuple)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

func TestOwnProcessHasSocketRefusesForRoot(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	tuple, err := clientTuple(accepted)
	if err != nil {
		t.Fatal(err)
	}
	before := ownSocketEUID
	ownSocketEUID = func() int { return 0 }
	defer func() { ownSocketEUID = before }()
	if ownProcessHasSocket(tuple) {
		t.Fatal("root matched a socket by holding it")
	}
}
