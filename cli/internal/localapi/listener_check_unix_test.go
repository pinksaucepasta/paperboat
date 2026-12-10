//go:build darwin || linux

package localapi

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A work socket another account bound (a squatted RunDir()/user after set-user) never gets the caller's requests:
// NewClient and CheckListener refuse a listener that is neither root nor the expected account.
func TestNewClientRefusesAListenerOfAnotherAccount(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("a root listener is always accepted; this test needs a listener that is not root")
	}
	socket := filepath.Join(localAPITestDir(t), "squat.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() { _ = server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.OpenConnections(ctx); err != nil {
		t.Fatalf("the rightful listener was refused: %v", err)
	}
	original := expectedListenerUID
	expectedListenerUID = func() int { return os.Geteuid() + 1 }
	t.Cleanup(func() { expectedListenerUID = original })
	squatted, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := squatted.OpenConnections(ctx); err == nil {
		t.Fatal("a request went to a listener of another account")
	}
	connection, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := CheckListener(connection); !errors.Is(err, ErrPermission) {
		t.Fatalf("CheckListener = %v, want ErrPermission", err)
	}
}
