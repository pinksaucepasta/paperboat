package machineguard

import (
	"errors"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// endConnections also ends a download as fast as this computer takes it: its next byte moves all the time.
func TestEndFastDownload(t *testing.T) {
	const ip, rounds = "203.0.113.11", 10 // an address for documentation (RFC 5737)
	if os.Getenv("CI") == "" || os.Geteuid() != 0 {
		t.Skip("adds an address and ends connections: root on a CI machine")
	}
	if out, err := exec.Command("/sbin/ifconfig", "lo0", "alias", ip, "netmask", "255.255.255.255").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("/sbin/ifconfig", "lo0", "-alias", ip).Run() })
	listener, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	failed := 0
	for round := range rounds {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		far, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for data := make([]byte, 256<<10); ; {
				if _, err := far.Write(data); err != nil {
					return
				}
			}
		}()
		ended, got := make(chan error, 1), int64(0)
		go func() { n, err := io.Copy(io.Discard, conn); got = n; ended <- err }()
		time.Sleep(300*time.Millisecond + time.Duration(round%10)*17*time.Millisecond)
		tuple := socketTuple{Source: conn.LocalAddr().(*net.TCPAddr).AddrPort(), Destination: conn.RemoteAddr().(*net.TCPAddr).AddrPort()}
		tuple.Source = netip.AddrPortFrom(tuple.Source.Addr().Unmap(), tuple.Source.Port())
		tuple.Destination = netip.AddrPortFrom(tuple.Destination.Addr().Unmap(), tuple.Destination.Port())
		var open []openConnection
		if err := eachPCB(true, func(p pcb) {
			if p.tuple == tuple {
				open = append(open, openConnection{socketTuple: tuple, seq: p.next, ack: p.sent})
			}
		}); err != nil || len(open) != 1 {
			t.Fatalf("the connection in the list: %v, %v", open, err)
		}
		start := time.Now()
		err = endConnections(programRun{}, open)
		took := time.Since(start)
		if err != nil {
			failed++
		}
		_ = conn.Close()
		_ = far.(*net.TCPConn).SetLinger(0) // gone before the address is
		_ = far.Close()
		end := <-ended
		t.Logf("round %d: %v after %s, %d MB, reader: %v", round, err, took.Round(100*time.Microsecond), got>>20, end)
	}
	if failed > 0 {
		t.Fatalf("%d of %d downloads went on", failed, rounds)
	}
}

// The far end of a connection takes the reset sent in the program's name, and only that one of its connections ends.
func TestSendToFarEnd(t *testing.T) {
	const ip, ip6 = "203.0.113.12", "2001:db8::12" // for documentation (RFC 5737, RFC 3849)
	if os.Getenv("CI") == "" || os.Geteuid() != 0 {
		t.Skip("adds an address and ends connections: root on a CI machine")
	}
	for address, family := range map[string][]string{ip: {"inet", ip, "netmask", "255.255.255.255"}, ip6: {"inet6", ip6, "prefixlen", "128"}} {
		if out, err := exec.Command("/sbin/ifconfig", append([]string{"lo0"}, append(family, "alias")...)...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		t.Cleanup(func() { _ = exec.Command("/sbin/ifconfig", "lo0", family[0], address, "-alias").Run() })
		listener, err := net.Listen("tcp", net.JoinHostPort(address, "0"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		connect := func() (near, far net.Conn) {
			near, err := net.Dial("tcp", listener.Addr().String())
			if err == nil {
				far, err = listener.Accept()
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = near.Close(); _ = far.Close() })
			_, _ = near.Write([]byte("request"))
			_, _ = far.Read(make([]byte, 7))
			return near, far
		}
		near, far := connect()
		_, other := connect()
		f := flow{socketTuple: socketTuple{Source: near.LocalAddr().(*net.TCPAddr).AddrPort(), Destination: near.RemoteAddr().(*net.TCPAddr).AddrPort()}}
		if err := eachPCB(true, func(p pcb) {
			if p.tuple == f.socketTuple {
				f.sent, f.received = p.sent, p.next
			}
		}); err != nil {
			t.Fatal(err)
		}
		if err := sendToFarEnd(f, tcpResetACK); err != nil {
			t.Fatal(err)
		}
		if err := sendToFarEnd(f, tcpACK); err != nil {
			t.Fatal(err)
		}
		for name, conn := range map[string]net.Conn{"its far end": far, "the program": near} {
			_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, syscall.ECONNRESET) {
				t.Fatalf("%s: %s is not told: %v", address, name, err)
			}
		}
		_ = other.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
		if _, err := other.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("%s: another connection: %v", address, err)
		}
	}
}
