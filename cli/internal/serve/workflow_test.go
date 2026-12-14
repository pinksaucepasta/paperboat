package serve

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// Ported from the deleted StartLocal test onto StartLoopback: the live server
// binds the requested loopback port and refuses a conflicting second bind.
func TestLocalRequestedPortAndConflict(t *testing.T) {
	file := filepath.Join(t.TempDir(), "index.html")
	if err := os.WriteFile(file, []byte("private"), 0o600); err != nil {
		t.Fatal(err)
	}
	source := mustResolveSource(t, file)
	handler, err := NewHandler(HandlerConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	probe, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(probe.Addr().(*net.TCPAddr).Port)
	probe.Close()
	server, err := StartLoopback(handler, port)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Shutdown(context.Background()) })
	if server.Port() != port {
		t.Fatalf("port = %d, want %d", server.Port(), port)
	}
	conflictHandler, err := NewHandler(HandlerConfig{Source: source})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := StartLoopback(conflictHandler, port); err == nil {
		t.Fatal("conflicting requested port was accepted")
	}
}
