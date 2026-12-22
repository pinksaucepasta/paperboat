package machineservices

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseLsofNames(t *testing.T) {
	got := parseLsofNames([]byte("p812\ncnode\nf23\nn127.0.0.1:3000\nn[::1]:3000\np900\ncpostgres\nf5\nn*:5432\nnbroken\n"))
	if len(got) != 2 || got[3000] != "node" || got[5432] != "postgres" {
		t.Fatalf("names = %v", got)
	}
}

func TestListenerNamesNamesThisProgram(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	name := strings.ToLower(ListenerNames(context.Background(), []uint16{port})[port])
	program := strings.ToLower(filepath.Base(os.Args[0]))
	if runtime.GOOS == "windows" {
		program = strings.TrimSuffix(program, ".exe")
	}
	// Linux keeps 15 characters of a program's name and lsof 9.
	if name == "" || !strings.HasPrefix(name, program[:min(9, len(program))]) {
		t.Fatalf("port %d is named %q, want %q", port, name, program)
	}
}
