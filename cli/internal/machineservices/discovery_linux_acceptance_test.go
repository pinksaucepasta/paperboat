//go:build linux

package machineservices

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// foreignListenerOutsideRuntimeWindow listens on loopback with an ephemeral port that discovery
// does not hide. Discovery hides another user's listener inside that user's Paperboat runtime
// window on purpose, so a port there would make the test flaky: re-listen until the port is outside.
func foreignListenerOutsideRuntimeWindow() (net.Listener, error) {
	for attempt := 0; attempt < 64; attempt++ {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		port := uint16(listener.Addr().(*net.TCPAddr).Port)
		if !paperboatRuntimeListener(uint64(os.Getuid()), port) {
			return listener, nil
		}
		_ = listener.Close()
	}
	return nil, fmt.Errorf("no ephemeral port outside the runtime window after 64 tries")
}

func TestSnapshotListsForeignUIDListener(t *testing.T) {
	if os.Getenv("PAPERBOAT_FOREIGN_UID_LISTENER") == "1" {
		listener, err := foreignListenerOutsideRuntimeWindow()
		if err != nil {
			os.Exit(2)
		}
		defer listener.Close()
		neighbor, err := foreignListenerOutsideRuntimeWindow()
		if err != nil {
			os.Exit(2)
		}
		defer neighbor.Close()
		fmt.Println(listener.Addr().(*net.TCPAddr).Port, neighbor.Addr().(*net.TCPAddr).Port)
		_, _ = bufio.NewReader(os.Stdin).ReadByte()
		os.Exit(0)
	}
	if os.Geteuid() != 0 {
		t.Skip("requires root to create a listener under a different UID")
	}
	// go test builds the binary under a root-only directory the foreign UID cannot execute from.
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	directory, err := os.MkdirTemp("", "foreign-uid-listener")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	if err = os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(directory, "machineservices.test")
	if err = os.WriteFile(executable, data, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(executable, "-test.run=^TestSnapshotListsForeignUIDListener$")
	cmd.Env = append(os.Environ(), "PAPERBOAT_FOREIGN_UID_LISTENER=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(line)
	if len(fields) != 2 {
		t.Fatal("invalid foreign listener ports")
	}
	port, err := strconv.ParseUint(fields[0], 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	neighborPort, err := strconv.ParseUint(fields[1], 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	services, err := Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []uint16{uint16(port), uint16(neighborPort)} {
		if !slices.Contains(services, Service{Port: wanted, Loopback: "127.0.0.1", OtherUser: true}) {
			t.Fatalf("another user's listener %d is absent: %#v", wanted, services)
		}
	}
	explicit, err := ProbeExplicit(context.Background(), []Service{{Port: uint16(port), Loopback: "127.0.0.1"}})
	if err != nil || len(explicit) != 1 || explicit[0].Port != uint16(port) {
		t.Fatalf("explicit foreign listener denied: %#v %v", explicit, err)
	}
}
