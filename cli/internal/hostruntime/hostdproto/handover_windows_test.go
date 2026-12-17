//go:build windows

package hostdproto

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
	"golang.org/x/sys/windows"
)

// The Windows handover (W21 Part B step 3): a new generation that dies before its commit leaves the old one serving
// without ever stopping; one that fails after the old one stopped accepting makes the old one serve again; one that
// acknowledges ends the old one's handover. Each generation has its own pipes, so nothing is bound again by name
// (a pipe with a connected instance cannot be: a Windows test VM 2026-11-11).
func TestWindowsHandoverStopsOnlyAtCommitAndResumesWithoutAnAck(t *testing.T) {
	suffix := make([]byte, 8)
	_, _ = rand.Read(suffix)
	path := `\\.\pipe\paperboat-handover-test-` + hex.EncodeToString(suffix)
	token := bytes.Repeat([]byte{7}, installationTokenBytes)
	listener, err := winio.ListenPipe(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	runtime := testRuntimeListener(t)
	var mu sync.Mutex
	stops, resumes := 0, 0
	config := HandoverConfig{
		Token:    token,
		Listener: func() net.Listener { return listener },
		Share: func(pid uint32) ([]byte, error) {
			if pid != uint32(os.Getpid()) {
				return nil, errors.New("shared with another process than the pipe client")
			}
			return ShareSocket(runtime, pid)
		},
		StopAccepting: func(context.Context) error { mu.Lock(); defer mu.Unlock(); stops++; return nil },
		Resume:        func(context.Context) error { mu.Lock(); defer mu.Unlock(); resumes++; return nil },
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeHandover(ctx, config) }()
	// Between two attempts the old generation may not have its next pipe instance up yet.
	dial := func(token []byte) (*Handover, error) {
		deadline := time.Now().Add(2 * time.Second)
		for {
			h, shared, err := DialHandover(ctx, path, token)
			if err == nil {
				handle, openErr := OpenSharedSocket(shared)
				if openErr != nil {
					return nil, errors.Join(openErr, h.Close())
				}
				_ = windows.Closesocket(handle)
			}
			if !errors.Is(err, ErrNoHandover) || time.Now().After(deadline) {
				return h, err
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	counts := func() (int, int) { mu.Lock(); defer mu.Unlock(); return stops, resumes }

	if _, err := dial(bytes.Repeat([]byte{8}, installationTokenBytes)); err == nil {
		t.Fatal("a wrong token was answered")
	}
	h, err := dial(token)
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Close() // the new generation dies before its commit
	h, err = dial(token)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := counts(); s != 0 {
		t.Fatalf("the old generation stopped %d times before any commit", s)
	}
	bindErr := errors.New("activation failed")
	if err := h.Commit(func() error { return bindErr }); !errors.Is(err, bindErr) {
		t.Fatalf("Commit = %v, want the activation error", err)
	}
	_ = h.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if s, r := counts(); s == 1 && r == 1 {
			break
		}
		if time.Now().After(deadline) {
			s, r := counts()
			t.Fatalf("after an unacknowledged commit: %d stops, %d resumes; want 1 and 1", s, r)
		}
	}
	h, err = dial(token)
	if err != nil {
		t.Fatal(err)
	}
	activated := false
	if err := h.Commit(func() error {
		// The old generation has stopped accepting before the new one activates.
		if s, _ := counts(); s != 2 {
			return errors.New("activated before the old generation stopped accepting")
		}
		activated = true
		return nil
	}); err != nil || !activated {
		t.Fatalf("Commit = %v (activated %v)", err, activated)
	}
	_ = h.Close()
	if err := <-served; err != nil {
		t.Fatalf("ServeHandover after a completed handover = %v", err)
	}
	if s, r := counts(); s != 2 || r != 1 {
		t.Fatalf("%d stops, %d resumes; want 2 and 1", s, r)
	}
}

// testRuntimeListener is a listening socket held as hostd holds the runtime listener: a file not associated with this
// process's completion port, so whoever it is shared with can accept on it.
func testRuntimeListener(t *testing.T) *os.File {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	file, err := listener.(*net.TCPListener).File()
	_ = listener.Close()
	if err != nil {
		t.Fatal(err)
	}
	file.Fd()
	t.Cleanup(func() { _ = file.Close() })
	return file
}

// The runtime listener shared between processes stays one listening socket: acceptance moves from one holder to the
// next (ReleaseListener) and a connection dialed in between waits in its queue for the next one instead of being
// refused. Before the release the next holder cannot accept: the completion port association belongs to the socket.
func TestWindowsSharedListenerMovesAcceptWithoutRefusing(t *testing.T) {
	runtime := testRuntimeListener(t)
	adopt := func() *os.File {
		t.Helper()
		shared, err := ShareSocket(runtime, uint32(os.Getpid()))
		if err != nil {
			t.Fatal(err)
		}
		handle, err := OpenSharedSocket(shared)
		if err != nil {
			t.Fatal(err)
		}
		file := os.NewFile(uintptr(handle), "shared")
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	serve := func(listener net.Listener, name string) {
		go func() {
			for {
				connection, err := listener.Accept()
				if err != nil {
					return
				}
				_, _ = connection.Write([]byte(name + "\n"))
				_ = connection.Close()
			}
		}()
	}
	greet := func(connection net.Conn) string {
		t.Helper()
		_ = connection.SetDeadline(time.Now().Add(5 * time.Second))
		line, err := bufio.NewReader(connection).ReadString('\n')
		if err != nil {
			t.Fatalf("greeting: %v", err)
		}
		return line
	}
	oldFile, newFile := adopt(), adopt()
	old, err := net.FileListener(oldFile)
	if err != nil {
		t.Fatal(err)
	}
	address := old.Addr().String()
	serve(old, "old")
	if early, err := net.FileListener(newFile); err == nil {
		_ = early.Close()
		t.Fatal("a second process accepted on the socket before the first released it")
	}
	first, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if got := greet(first); got != "old\n" {
		t.Fatalf("before the move: %q", got)
	}
	if err := ReleaseListener(old.(*net.TCPListener)); err != nil {
		t.Fatal(err)
	}
	queued, err := net.DialTimeout("tcp", address, 2*time.Second)
	if err != nil {
		t.Fatalf("a connection between the holders was refused: %v", err)
	}
	defer queued.Close()
	next, err := net.FileListener(newFile)
	if err != nil {
		t.Fatalf("the next holder could not accept after the release: %v", err)
	}
	defer next.Close()
	serve(next, "new")
	if got := greet(queued); got != "new\n" {
		t.Fatalf("the queued connection was answered by %q", got)
	}
}
