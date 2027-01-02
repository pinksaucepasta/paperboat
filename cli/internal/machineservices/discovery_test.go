package machineservices

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"
)

func TestSnapshot(t *testing.T) {
	// macOS can hide every other program's listeners: with none of its own the answer would be "unknown", an error.
	defer listenTCP4(t, "127.0.0.1:0").Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	services, err := Snapshot(ctx)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}

	for _, s := range services {
		if s.Port == 0 {
			t.Errorf("expected non-zero port")
		}
		if s.Loopback != "127.0.0.1" && s.Loopback != "::1" {
			t.Errorf("unexpected loopback %q", s.Loopback)
		}
	}
}

func TestSnapshotIncludesOwnedListenerAndExcludesNoncanonicalLoopback(t *testing.T) {
	owned := listenTCP4(t, "127.0.0.1:0")
	defer owned.Close()
	ownedPort := uint16(owned.Addr().(*net.TCPAddr).Port)

	noncanonical, err := listenNoncanonicalOnFreeCanonicalPort(t)
	if err != nil {
		t.Logf("noncanonical loopback unavailable on this OS: %v", err)
	}
	var noncanonicalPort uint16
	if err == nil {
		defer noncanonical.Close()
		noncanonicalPort = uint16(noncanonical.Addr().(*net.TCPAddr).Port)
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		services, snapshotErr := Snapshot(context.Background())
		if snapshotErr != nil {
			t.Fatal(snapshotErr)
		}
		ownedFound, noncanonicalFound := false, false
		for _, service := range services {
			ownedFound = ownedFound || service.Port == ownedPort && service.Loopback == "127.0.0.1"
			noncanonicalFound = noncanonicalFound || noncanonicalPort != 0 && service.Port == noncanonicalPort
		}
		if noncanonicalFound && canonicalPortFree(noncanonicalPort) {
			t.Fatalf("noncanonical 127.0.0.2 listener %d was advertised as canonical loopback", noncanonicalPort)
		}
		if noncanonicalFound {
			// Another process took this port on the canonical loopback after the pick: the 127.0.0.2 listener is
			// still not the one advertised, so move it to a port nobody holds and look again.
			noncanonical.Close()
			noncanonical, _ = listenNoncanonicalOnFreeCanonicalPort(t)
			noncanonicalPort = uint16(noncanonical.Addr().(*net.TCPAddr).Port)
			defer noncanonical.Close()
			ownedFound = false // this snapshot did not test the new listener
		}
		if ownedFound {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("owned listener %d absent from snapshot: %#v", ownedPort, services)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// listenNoncanonicalOnFreeCanonicalPort listens on 127.0.0.2 with a port nothing holds on 127.0.0.1 or ::1. The kernel
// gives a 127.0.0.2 listener a port another process may already hold on 127.0.0.1, and the snapshot reports a port
// only (Service has no address), so that other listener would look like the noncanonical one advertised.
func listenNoncanonicalOnFreeCanonicalPort(t *testing.T) (net.Listener, error) {
	t.Helper()
	for range 50 {
		listener, err := net.Listen("tcp4", "127.0.0.2:0")
		if err != nil {
			return nil, err
		}
		if canonicalPortFree(uint16(listener.Addr().(*net.TCPAddr).Port)) {
			return listener, nil
		}
		listener.Close()
	}
	t.Fatal("no 127.0.0.2 port free on the canonical loopback in 50 tries")
	return nil, nil
}

// canonicalPortFree says whether nothing listens on port at 127.0.0.1 or, when the OS has it, ::1.
func canonicalPortFree(port uint16) bool {
	hosts := []string{"127.0.0.1"}
	if probe, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		probe.Close()
		hosts = append(hosts, "::1")
	}
	for _, host := range hosts {
		probe, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(int(port))))
		if err != nil {
			return false
		}
		probe.Close()
	}
	return true
}

func listenTCP4(t *testing.T, address string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func TestNormalize(t *testing.T) {
	input := []Service{
		{Port: 8080, Loopback: "127.0.0.1"},
		{Port: 8080, Loopback: "127.0.0.1"}, // Duplicate
		{Port: 3000, Loopback: "::1"},
		{Port: 0, Loopback: "127.0.0.1"},      // Invalid port
		{Port: 9000, Loopback: "192.168.1.1"}, // Non-loopback
	}

	output := normalize(input)
	if len(output) != 2 {
		t.Fatalf("expected 2 services, got %d", len(output))
	}

	if output[0].Port != 3000 || output[0].Loopback != "::1" {
		t.Errorf("unexpected first service: %+v", output[0])
	}
	if output[1].Port != 8080 || output[1].Loopback != "127.0.0.1" {
		t.Errorf("unexpected second service: %+v", output[1])
	}
}

func TestNormalizePrefersTheDaemonUsersListener(t *testing.T) {
	got := normalize([]Service{{Port: 3000, Loopback: "127.0.0.1", OtherUser: true}, {Port: 3000, Loopback: "127.0.0.1"}, {Port: 5432, Loopback: "127.0.0.1", OtherUser: true}})
	if len(got) != 2 || got[0].OtherUser || !got[1].OtherUser {
		t.Fatalf("services=%#v", got)
	}
}
