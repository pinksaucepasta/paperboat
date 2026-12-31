//go:build !windows

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/pinksaucepasta/paperboat/cli/internal/session"
)

// the session package's terminalCleanupSequence: leave the alternate screen, mouse and paste modes, show the cursor.
const detachCleanupSequence = "\x1b[=0u\x1b[>4m\x1b[0m\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1015l\x1b[?2004l\x1b[?1049l\x1b[=0u\x1b[>4m\x1b[0m\x1b[?25h"

// fakeAttachedLink is an attached terminal link: its remote session outlives it, and closing it makes Wait report
// the cancelled reattach's 130, as tunnel.ReconnectingConn does.
type fakeAttachedLink struct {
	once   sync.Once
	closed chan struct{}
}

func (l *fakeAttachedLink) Read([]byte) (int, error)    { <-l.closed; return 0, io.EOF }
func (l *fakeAttachedLink) Write(p []byte) (int, error) { return len(p), nil }
func (l *fakeAttachedLink) Resize(uint16, uint16) error { return nil }
func (l *fakeAttachedLink) Wait() (int, error)          { <-l.closed; return 130, nil }
func (l *fakeAttachedLink) Close() error                { l.once.Do(func() { close(l.closed) }); return nil }

type detachTestInput struct{ escape *escapeInput }

func (i detachTestInput) Write(p []byte) (int, error) { return i.escape.Write(p) }
func (detachTestInput) Close() error                  { return nil }

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *lockedBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

// On a terminal, Enter ~ . detaches: pb exits 0 and restores the terminal (the cleanup sequence after the session), and
// the remote session stays alive (only the attached link closes).
func TestUserDetachOnATerminalExitsZeroAndRestoresTheTerminal(t *testing.T) {
	master, terminal, err := pty.Open()
	if err != nil {
		t.Skipf("no pty: %v", err)
	}
	defer master.Close()
	defer terminal.Close()
	stdin := os.Stdin
	os.Stdin = terminal
	defer func() { os.Stdin = stdin }()
	var screen lockedBuffer
	go func() { _, _ = io.Copy(&screen, master) }()

	link := &fakeAttachedLink{closed: make(chan struct{})}
	sink := &escapeSink{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := runEscapableSession(ctx, link, func() { _ = link.Close() }, func(detach func()) io.WriteCloser {
			return detachTestInput{&escapeInput{out: sink, lineStart: true, reconnect: func() {}, disconnect: detach}}
		}, session.WithOutput(terminal))
		done <- result{code, err}
	}()
	// The ~ counts only as a keystroke of its own, so type each key separately.
	for _, key := range []string{"\r", "~", "."} {
		time.Sleep(100 * time.Millisecond)
		if _, err := master.Write([]byte(key)); err != nil {
			t.Fatal(err)
		}
	}
	var got result
	select {
	case got = <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("Enter ~ . did not end the session")
	}
	if got.code != 0 || got.err != nil {
		t.Fatalf("detach exited %d, %v; want 0", got.code, got.err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for strings.Count(screen.String(), detachCleanupSequence) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if count := strings.Count(screen.String(), detachCleanupSequence); count < 2 {
		t.Fatalf("terminal cleanup written %d times, want at start and again at detach; screen %q", count, screen.String())
	}
	if strings.Contains(sink.String(), ".") {
		t.Fatalf("the escape leaked to the remote: %q", sink.String())
	}
	select {
	case <-link.closed:
	default:
		t.Fatal("detach left the attached link open")
	}
}
