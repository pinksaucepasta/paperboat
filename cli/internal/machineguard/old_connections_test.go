//go:build linux || darwin || windows

package machineguard

import (
	"bufio"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"testing"
	"time"
)

const holdAddressEnv = "PAPERBOAT_TEST_HOLD_ADDRESS"

// TestHoldConnection is the other program of TestEndDirect: it echoes each byte of stdin over one connection, whose both
// ends are its own.
func TestHoldConnection(t *testing.T) {
	address := os.Getenv(holdAddressEnv)
	if address == "" {
		t.Skip("run by TestEndDirect")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	far, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(far, far) }()
	go func() { _, _ = io.Copy(conn, os.Stdin) }()
	_, _ = io.Copy(os.Stdout, conn)
}

// The program that read the PAC loses what it has open to a public address, also while it only receives, and nothing else
// of it; another program's connection to the same address stays, and another user's program is refused.
func TestEndDirect(t *testing.T) {
	const ip = "203.0.113.9" // for documentation (RFC 5737)
	if os.Getenv("CI") == "" || runtime.GOOS != "windows" && os.Geteuid() != 0 {
		t.Skip("adds an address and ends connections: root on a CI machine")
	}
	add, remove := []string{"ip", "address", "add", ip + "/32", "dev", "lo"}, []string{"ip", "address", "del", ip + "/32", "dev", "lo"}
	switch runtime.GOOS {
	case "darwin":
		add, remove = []string{"/sbin/ifconfig", "lo0", "alias", ip, "netmask", "255.255.255.255"}, []string{"/sbin/ifconfig", "lo0", "-alias", ip}
	case "windows":
		add = []string{"netsh", "interface", "ipv4", "add", "address", "Loopback Pseudo-Interface 1", ip, "255.255.255.255"}
		remove = []string{"netsh", "interface", "ipv4", "delete", "address", "Loopback Pseudo-Interface 1", ip}
	}
	if out, err := exec.Command(add[0], add[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command(remove[0], remove[1:]...).Run() })
	if runtime.GOOS == "windows" {
		time.Sleep(4 * time.Second) // the new address is checked for duplicates before it can be used
	}
	serve := func(address string, each func(net.Conn)) string {
		listener, err := net.Listen("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				t.Cleanup(func() { _ = conn.Close() })
				go each(conn)
			}
		}()
		return listener.Addr().String()
	}
	dial := func(network, address string) net.Conn {
		conn, err := net.Dial(network, address)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn
	}
	echo := func(conn net.Conn) { _, _ = io.Copy(conn, conn) }
	send := func(conn net.Conn) {
		for {
			if _, err := conn.Write(make([]byte, 4096)); err != nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	public := serve(net.JoinHostPort(ip, "0"), echo)
	quiet, download, local := dial("tcp", public), dial("tcp", serve(net.JoinHostPort(ip, "0"), send)), dial("tcp", serve("127.0.0.1:0", echo))
	reader := dial("tcp", serve("127.0.0.1:0", echo))

	other := exec.Command(os.Args[0], "-test.run=^TestHoldConnection$")
	other.Env = append(os.Environ(), holdAddressEnv+"="+net.JoinHostPort(ip, "0"))
	in, _ := other.StdinPipe()
	out, _ := other.StdoutPipe()
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	answers := bufio.NewReader(out)
	otherAnswers := func() {
		t.Helper()
		answer := make(chan error, 1)
		go func() {
			_, _ = in.Write([]byte("x\n"))
			_, err := answers.ReadString('x')
			answer <- err
		}()
		select {
		case err := <-answer:
			if err != nil {
				t.Fatalf("the other program's connection ended: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the other program's connection does not answer")
		}
	}
	otherAnswers()

	ended := map[string]chan error{"a quiet connection": make(chan error, 1), "a download": make(chan error, 1)}
	for name, conn := range map[string]net.Conn{"a quiet connection": quiet, "a download": download} {
		go func() { _, err := io.Copy(io.Discard, conn); ended[name] <- err }()
	}
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	client, server := reader.LocalAddr().(*net.TCPAddr).AddrPort(), reader.RemoteAddr().(*net.TCPAddr).AddrPort()
	if err := EndDirect("12345", client, server, nil); err == nil {
		t.Fatal("another user may end this program's connections")
	}
	kept := []netip.Prefix{netip.MustParsePrefix(ip + "/32")}
	if err := EndDirect(me.Uid, client, server, kept); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * switchDelay)
	for name, done := range ended {
		select {
		case err := <-done:
			t.Fatalf("%s to a kept network ended: %v", name, err)
		default:
		}
	}
	start := time.Now()
	if err := EndDirect(me.Uid, client, server, nil); err != nil {
		t.Fatal(err)
	}
	for name, done := range ended {
		select {
		case err := <-done:
			t.Logf("%s ended after %s: %v", name, time.Since(start).Round(time.Millisecond), err)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s did not end", name)
		}
	}
	otherAnswers()
	for _, conn := range []net.Conn{local, reader} {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Write([]byte{1}); err != nil {
			t.Fatalf("a connection on this computer ended: %v", err)
		}
		if _, err := io.ReadFull(conn, make([]byte, 1)); err != nil {
			t.Fatalf("a connection on this computer ended: %v", err)
		}
	}
}
