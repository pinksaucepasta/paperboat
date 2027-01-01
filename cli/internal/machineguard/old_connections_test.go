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
	const ip, ip6 = "203.0.113.9", "2001:db8::9" // for documentation (RFC 5737, RFC 3849)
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
	add6, remove6 := []string{"ip", "address", "add", ip6 + "/128", "dev", "lo", "nodad"}, []string{"ip", "address", "del", ip6 + "/128", "dev", "lo"}
	switch runtime.GOOS {
	case "darwin":
		add6, remove6 = []string{"/sbin/ifconfig", "lo0", "inet6", ip6, "prefixlen", "128", "alias"}, []string{"/sbin/ifconfig", "lo0", "inet6", ip6, "-alias"}
	case "windows":
		add6 = []string{"netsh", "interface", "ipv6", "add", "address", "Loopback Pseudo-Interface 1", ip6 + "/128"}
		remove6 = []string{"netsh", "interface", "ipv6", "delete", "address", "Loopback Pseudo-Interface 1", ip6}
	}
	for _, command := range [][]string{add, add6} {
		if out, err := exec.Command(command[0], command[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", command, err, out)
		}
	}
	t.Cleanup(func() {
		_ = exec.Command(remove[0], remove[1:]...).Run()
		_ = exec.Command(remove6[0], remove6[1:]...).Run()
	})
	if runtime.GOOS == "windows" {
		time.Sleep(4 * time.Second) // the new address is checked for duplicates before it can be used
	}
	// Linux adds the route to a new IPv6 address a moment after the address itself, from a kernel worker.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		conn, err := net.Dial("udp", net.JoinHostPort(ip6, "9"))
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatal(err)
		}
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

	// What a browser opens beside TCP over IPv4. Windows ends these at their next packet.
	others := map[string]net.Conn{"an IPv6 connection": dial("tcp", serve(net.JoinHostPort(ip6, "0"), echo))}
	for name, address := range map[string]string{"HTTP/3 over IPv4": ip, "HTTP/3 over IPv6": ip6} {
		far, err := net.ListenPacket("udp", net.JoinHostPort(address, "443"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = far.Close() })
		go func() {
			data := make([]byte, 64)
			for {
				n, from, err := far.ReadFrom(data)
				if err != nil {
					return
				}
				_, _ = far.WriteTo(data[:n], from)
			}
		}()
		others[name] = dial("udp", net.JoinHostPort(address, "443"))
	}
	echoes := func(conn net.Conn) error {
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		if _, err := conn.Write([]byte{1}); err != nil {
			return err
		}
		_, err := conn.Read(make([]byte, 1))
		return err
	}
	for name, conn := range others {
		if err := echoes(conn); err != nil {
			t.Fatalf("%s before the switch: %v", name, err)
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
	// One still being opened, over this machine's real network: nobody answers at this address.
	opening := make(chan error, 1)
	go func() { _, err := net.DialTimeout("tcp", "203.0.113.200:443", time.Minute); opening <- err }()
	select {
	case err := <-opening:
		t.Logf("not checked, this network refuses at once: a connection that is being opened: %v", err)
	case <-time.After(2 * time.Second):
		ended["a connection that is being opened"] = opening
	}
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
	kept := []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")}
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
	for name, conn := range others {
		err := echoes(conn)
		for deadline := time.Now().Add(5 * time.Second); err == nil && time.Now().Before(deadline); err = echoes(conn) {
			time.Sleep(50 * time.Millisecond)
		}
		if err == nil {
			t.Fatalf("%s goes on", name)
		}
		t.Logf("%s ended: %v", name, err)
	}
	if mayBeDirect(me.Uid) {
		t.Fatal("the switch says that it left something")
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
