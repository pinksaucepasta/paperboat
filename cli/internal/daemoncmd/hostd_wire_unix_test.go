//go:build darwin || linux

package daemoncmd

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// The health request and the release question against a real hostd lifecycle server.
func TestAskHostdReadsTheRunningRelease(t *testing.T) {
	root, err := os.MkdirTemp("/tmp", "pbhh-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	token := bytes.Repeat([]byte{7}, 32)
	socket := filepath.Join(root, "run", "hostd.sock")
	server, err := hostdproto.NewServer(hostdproto.SocketConfig{SocketPath: socket, StatePath: filepath.Join(root, "state", "fence.json"), UID: os.Geteuid(), GID: os.Getegid(), Token: token, APIMin: 1, APIMax: 1})
	if err != nil {
		t.Fatal(err)
	}
	listener, err := server.Listen(socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- server.Serve(ctx, listener) }()
	t.Cleanup(func() { cancel(); <-served })
	client, err := hostdproto.NewClient(socket, token, 2*time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	old := buildinfo.Version
	buildinfo.Version = "2026.11.30.2"
	t.Cleanup(func() { buildinfo.Version = old })
	if version, err := askHostd(t.Context(), client); err != nil || version != "2026.11.30.2" {
		t.Fatalf("version=%q err=%v", version, err)
	}
	// The wrong installation token is not an answer.
	stranger, err := hostdproto.NewClient(socket, bytes.Repeat([]byte{8}, 32), time.Second, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := askHostd(t.Context(), stranger); err == nil {
		t.Fatal("hostd answered a client without the installation token")
	}
	connection, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	_ = connection.Close()
}
