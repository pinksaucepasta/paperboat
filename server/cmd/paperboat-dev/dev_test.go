package main

import (
	"bufio"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/proxyprotocol"
)

func TestTakenPorts(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	number := listener.Addr().(*net.TCPAddr).Port
	p := port{"tcp", "127.0.0.1", number, "server"}
	if err := refuseTaken([]port{p}); err == nil || !strings.Contains(err.Error(), "the server needs it") {
		t.Fatalf("a taken port: %v", err)
	}
	_ = listener.Close()
	if err := refuseTaken([]port{p}); err != nil {
		t.Fatalf("a free port: %v", err)
	}
}

// What the kernel lists where a normal user may not try ports 80 and 443: an installed pb's 127.100.0.1 is not in the way.
func TestListedPorts(t *testing.T) {
	directory := t.TempDir() + "/"
	const head = "  sl  local_address rem_address   st\n"
	for name, text := range map[string]string{
		"tcp":  head + "   0: 0100647F:01BB 00000000:0000 0A\n   1: 010011AC:0050 0200A8C0:C001 01\n",
		"tcp6": head + "   0: 00000000000000000000000000000000:1C68 00000000000000000000000000000000:0000 0A\n",
		"udp":  head + "   0: 010011AC:01BB 00000000:0000 07\n",
	} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		port
		want bool
	}{
		{port{"tcp", "172.17.0.1", 443, ""}, false},
		{port{"tcp", "127.100.0.1", 443, ""}, true},
		{port{"tcp", "172.17.0.1", 80, ""}, false}, // a connection, not a listener
		{port{"tcp", "172.17.0.1", 7272, ""}, true},
		{port{"udp", "172.17.0.1", 443, ""}, true},
		{port{"udp", "192.168.0.2", 443, ""}, false},
	} {
		if got := listed(directory, c.port); got != c.want {
			t.Errorf("%s %s:%d listed = %v, want %v", c.network, c.host, c.number, got, c.want)
		}
	}
}

// A computer without Docker's bridge, or whose bridge is not there, takes its network address instead.
func TestOwnBridge(t *testing.T) {
	for _, gateways := range []string{"", "\n", "fd00::1\n", "8.8.8.8\n", "10.255.254.253\n", "127.0.0.1\n"} {
		if got := ownBridge(gateways); got.IsValid() {
			t.Errorf("ownBridge(%q) = %s", gateways, got)
		}
	}
	own := networkAddress()
	if !own.IsValid() {
		t.Skip("this computer has no private address")
	}
	if got := ownBridge("fd00::1\n10.255.254.253\n" + own.String() + "\n"); got != own {
		t.Errorf("ownBridge = %s, want %s", got, own)
	}
}

func TestProxyHeader(t *testing.T) {
	for _, client := range []string{"192.0.2.7:4711", "[2001:db8::7]:4711"} {
		want := netip.MustParseAddrPort(client)
		header := proxyprotocol.V2(proxyprotocol.Stream, want, netip.MustParseAddrPort("127.0.0.1:443"))
		reader := bufio.NewReader(strings.NewReader(string(header) + "hello"))
		got, err := readProxyHeader(reader)
		rest, _ := reader.ReadString(0)
		if err != nil || got != want || rest != "hello" {
			t.Errorf("%s: read %s, %v, then %q", client, got, err, rest)
		}
	}
}

func TestSourceChanges(t *testing.T) {
	s := &settings{root: t.TempDir()}
	g := &group{modules: []string{"server"}}
	write := func(name, text string) uint64 {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(s.root, "server", "docs"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.root, "server", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		sum, err := s.source(g)
		if err != nil {
			t.Fatal(err)
		}
		return sum
	}
	before := write("a.go", "one")
	if write("a_test.go", "x") != before || write("docs/a.md", "x") != before {
		t.Error("a test or a document rebuilds the server")
	}
	if write("a.go", "longer") == before || write("a.sql", "x") == before {
		t.Error("a changed file does not rebuild the server")
	}
}
