//go:build darwin || linux

package lanscan

import (
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// Root repeats the checks: only a plain host of this machine's own networks, never the machine itself, its loopback, link-local
// or metadata addresses, however they are written, and nothing the worker can reach without root.
func TestLocalTargetRefusesEverythingButOwnNetworkHosts(t *testing.T) {
	own := []netip.Prefix{netip.MustParsePrefix("192.168.1.10/24"), netip.MustParsePrefix("127.0.0.1/8"), netip.MustParsePrefix("169.254.3.4/16"), netip.MustParsePrefix("fd12::10/64"), netip.MustParsePrefix("fe80::1/64")}
	for _, target := range []string{"192.168.1.20:22", "[fd12::20]:443"} {
		if err := localTarget(netip.MustParseAddrPort(target), own); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	for _, target := range []string{"192.168.1.20:0", "192.168.1.10:22", "192.168.1.255:22", "127.0.0.1:22", "127.100.0.1:22", "169.254.169.254:80", "169.254.9.9:80",
		"[fe80::2%en0]:22", "[fe80::2]:22", "[::1]:22", "[fd12::10]:22", "[::ffff:192.168.1.20]:22", "[64:ff9b::7f00:1]:22", "224.0.0.251:5353", "255.255.255.255:9", "0.0.0.0:22", "10.9.9.9:22", "203.0.113.7:443"} {
		if err := localTarget(netip.MustParseAddrPort(target), own); !errors.Is(err, ErrRefusedTarget) {
			t.Errorf("%s: %v, want a refusal", target, err)
		}
	}
	if _, err := OpenTCP(netip.MustParseAddrPort("127.0.0.1:22")); !errors.Is(err, ErrRefusedTarget) {
		t.Errorf("OpenTCP to this machine: %v", err)
	}
	if _, err := OpenWake(netip.MustParseAddr("127.0.0.1")); !errors.Is(err, ErrRefusedTarget) {
		t.Errorf("OpenWake to this machine: %v", err)
	}
}

func TestConnectedWaitsForTheSocketAndNamesWhyItFailed(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := netip.MustParseAddrPort(listener.Addr().String())
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			_, _ = io.Copy(conn, conn)
			_ = conn.Close()
		}
	}()
	file, err := openSocket(address, unix.SOCK_STREAM)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := Connected(context.Background(), file)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reply := make([]byte, 5)
	if _, err := conn.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != "hello" || conn.RemoteAddr().String() != address.String() {
		t.Fatalf("reply %q from %v: %v", reply, conn.RemoteAddr(), err)
	}
	_ = listener.Close()

	file, err = openSocket(address, unix.SOCK_STREAM)
	if err == nil {
		_, err = Connected(context.Background(), file)
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("closed port: %v", err)
	}

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	pending, err := openSocket(address, unix.SOCK_STREAM)
	if err != nil {
		return // refused at once: nothing is left to wait for
	}
	if conn, err := Connected(cancelled, pending); conn != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v %v", conn, err)
	}
}
