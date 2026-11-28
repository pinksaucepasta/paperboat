//go:build darwin || linux

package localapi

import (
	"bytes"
	"context"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// unixPair is a connected pair of Unix stream sockets, the kind the local daemon hijacks for a peer stream.
func unixPair(t *testing.T) (client, server *net.UnixConn) {
	t.Helper()
	// shorttemp: t.TempDir() with these test names passes the macOS socket path limit (bind: invalid argument).
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(shorttemp.Dir(t), "s"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan *net.UnixConn, 1)
	go func() {
		connection, _ := listener.AcceptUnix()
		accepted <- connection
	}()
	client, err = net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal(err)
	}
	server = <-accepted
	if server == nil {
		t.Fatal("accept failed")
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	return client, server
}

// A client that sends its request and half-closes still gets the whole reply: on macOS poll reported the half-close
// as POLLHUP, the hangup watcher closed the stream, and `pb access machine` with a 280 KiB echo got a reset (P3).
func TestPeerStreamHalfCloseKeepsReplyFlowing(t *testing.T) {
	client, local := unixPair(t)
	remote, origin := unixPair(t)
	payload := bytes.Repeat([]byte("private TCP λ船\n0123456789abcdefghijklmnopqrstuvwxyz"), 6000) // ~300 KiB
	go func() {
		body, _ := io.ReadAll(origin)
		time.Sleep(500 * time.Millisecond) // the origin answers after the hangup watcher has polled the half-close
		_, _ = origin.Write(body)
		_ = origin.Close()
	}()
	streamCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go watchPeerHangup(streamCtx, local, Peer{}, cancel)
	bridged := make(chan struct{})
	go func() { defer close(bridged); defer cancel(); bridgePeerStream(streamCtx, local, remote) }()

	if _, err := client.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = client.SetReadDeadline(time.Now().Add(20 * time.Second))
	received, err := io.ReadAll(client)
	if err != nil {
		t.Fatalf("reply after half-close: %v (received %d of %d bytes)", err, len(received), len(payload))
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("received %d of %d bytes", len(received), len(payload))
	}
	select {
	case <-bridged:
	case <-time.After(10 * time.Second):
		t.Fatal("the bridge did not end after both directions ended")
	}
}

// A client that closes its whole socket, after a half-close or without one, still ends the stream.
func TestPeerHangupWatcherEndsOnFullClose(t *testing.T) {
	for _, halfFirst := range []bool{false, true} {
		client, local := unixPair(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); watchPeerHangup(ctx, local, Peer{}, cancel) }()
		if halfFirst {
			_ = client.CloseWrite()
			select {
			case <-done:
				t.Fatal("a half-close ended the stream")
			case <-time.After(time.Second):
			}
		}
		_ = client.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("full close (half-close first %v) did not end the stream", halfFirst)
		}
		if ctx.Err() == nil {
			t.Fatal("the watcher returned without canceling")
		}
		cancel()
	}
}
