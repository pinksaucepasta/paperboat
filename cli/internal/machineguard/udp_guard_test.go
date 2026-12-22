//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"testing"
	"time"
)

// askUDP sends one packet to destination and returns the answer.
func askUDP(destination, text string) (string, error) {
	conn, err := net.Dial("udp4", destination)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if _, err = conn.Write([]byte(text)); err != nil {
		return "", err
	}
	_ = conn.SetReadDeadline(time.Now().Add(700 * time.Millisecond))
	answer := make([]byte, 64<<10)
	n, err := conn.Read(answer)
	return string(answer[:n]), err
}

// checkUDPLease takes the UDP port of a machine whose TCP port of the same number is already served: the owner's packets
// reach the daemon and are answered from the same address, a program on every address gets none of them, before or after
// the lease ends, and neither does another OS user (foreign asks as one).
func checkUDPLease(t *testing.T, client *Client, hostname string, ip netip.Addr, port int, foreign func(destination string)) {
	t.Helper()
	packets, address, err := client.AcquireMachineUDP(t.Context(), "account-1", "machine-1", hostname, ip, port)
	if err != nil {
		t.Fatal(err)
	}
	if address != ip {
		t.Fatalf("UDP address %v, want the machine's %v", address, ip)
	}
	if err = client.ApplyPolicy(t.Context()); err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	seen := make(chan string, 64)
	go func() {
		served <- packets.Serve(func(from netip.AddrPort, payload []byte) {
			seen <- string(payload)
			packets.Send(from, append([]byte("guard:"), payload...))
		})
	}()
	destination := net.JoinHostPort(ip.String(), strconv.Itoa(port))
	echo := func() {
		t.Helper()
		var answer string
		for range 5 { // Windows hands the packets over on a pipe the daemon first has to open
			if answer, err = askUDP(destination, "hello"); err == nil {
				break
			}
		}
		if answer != "guard:hello" {
			t.Fatalf("protected UDP answer %q: %v", answer, err)
		}
	}
	echo()
	program, err := net.ListenPacket("udp4", "0.0.0.0:"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("a program cannot bind the UDP port on every address: %v", err)
	}
	defer program.Close()
	stolen := make(chan string, 1)
	go func() {
		buffer := make([]byte, 64)
		if n, _, err := program.ReadFrom(buffer); err == nil {
			stolen <- string(buffer[:n])
		}
	}()
	echo()
	for len(seen) > 0 {
		<-seen
	}
	foreign(destination)
	// A flow under way when the lease ends must not reach the program either.
	flow, err := net.Dial("udp4", destination)
	if err != nil {
		t.Fatal(err)
	}
	defer flow.Close()
	if _, err = flow.Write([]byte("flow")); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-seen:
		if got != "flow" {
			t.Fatalf("a foreign packet reached the daemon: %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the owner's flow did not reach the daemon")
	}
	if err = packets.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-served:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("serve ended with %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serve did not end with its listener")
	}
	_, _ = flow.Write([]byte("late"))
	if answer, err := askUDP(destination, "late"); err == nil {
		t.Fatalf("a withdrawn UDP address answered %q", answer)
	}
	select {
	case got := <-stolen:
		t.Fatalf("a program on every address got the packet %q", got)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestGuardUDPForeignProbe(t *testing.T) {
	destination := os.Getenv("PAPERBOAT_GUARD_UDP_PROBE")
	if destination == "" {
		t.Skip("subprocess fixture")
	}
	if answer, err := askUDP(destination, "foreign"); err == nil {
		t.Fatalf("another OS user got %q", answer)
	}
}
