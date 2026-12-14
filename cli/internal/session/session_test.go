package session

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
)

type testConn struct {
	io.Reader
	writes       bytes.Buffer
	wait         chan struct{}
	code         int
	closed       atomic.Bool
	halfClosed   atomic.Bool
	halfCloseErr error
}

func (c *testConn) Write(p []byte) (int, error) { return c.writes.Write(p) }
func (c *testConn) Close() error {
	c.closed.Store(true)
	select {
	case <-c.wait:
	default:
		close(c.wait)
	}
	return nil
}
func (c *testConn) Resize(uint16, uint16) error { return nil }
func (c *testConn) Wait() (int, error)          { <-c.wait; return c.code, nil }
func (c *testConn) CloseWrite() error           { c.halfClosed.Store(true); return c.halfCloseErr }

type sink struct{ bytes.Buffer }

func (s *sink) Close() error { return nil }

type failingSink struct{}

func (failingSink) Write([]byte) (int, error) { return 0, errors.New("route lost") }
func (failingSink) Close() error              { return nil }

type resizeConn struct {
	rows uint16
	cols uint16
}

func (c *resizeConn) Read([]byte) (int, error)    { return 0, io.EOF }
func (c *resizeConn) Write(p []byte) (int, error) { return len(p), nil }
func (c *resizeConn) Resize(rows, cols uint16) error {
	c.rows, c.cols = rows, cols
	return nil
}
func (c *resizeConn) Close() error       { return nil }
func (c *resizeConn) Wait() (int, error) { return 0, nil }

func TestRunPropagatesRemoteOutputExitAndCloses(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut; _ = inR.Close(); _ = outR.Close() }()
	_, _ = inW.Write([]byte("input"))
	_ = inW.Close()
	c := &testConn{Reader: bytes.NewBufferString("output"), wait: make(chan struct{}), code: 7}
	go func() {
		for !c.halfClosed.Load() {
			time.Sleep(time.Millisecond)
		}
		close(c.wait)
	}()
	s := &sink{}
	code, err := Run(context.Background(), c, s)
	_ = outW.Close()
	got, _ := io.ReadAll(outR)
	if err != nil || code != 7 || string(got) != "output" || !c.closed.Load() || !c.halfClosed.Load() {
		t.Fatalf("code=%d err=%v output=%q closed=%v halfClosed=%v", code, err, got, c.closed.Load(), c.halfClosed.Load())
	}
}

// The host's in-band resize broadcast resizes Terminal.app's window to the last typer's size (a 100x1 window on the Mac VM, X-24), so no
// platform may pass it to the local terminal.
func TestRunDropsTheHostsInBandResizeRequest(t *testing.T) {
	inR, inW, _ := os.Pipe()
	_ = inW.Close()
	var out bytes.Buffer
	oldIn := os.Stdin
	os.Stdin = inR
	defer func() { os.Stdin = oldIn; _ = inR.Close() }()
	c := &testConn{Reader: bytes.NewBufferString("a\x1b[8;1;100tb"), wait: make(chan struct{})}
	go func() {
		for !c.halfClosed.Load() {
			time.Sleep(time.Millisecond)
		}
		close(c.wait)
	}()
	if _, err := Run(context.Background(), c, &sink{}, WithOutput(&out)); err != nil {
		t.Fatal(err)
	}
	if out.String() != "ab" {
		t.Fatalf("local terminal received %q, want the resize request removed", out.String())
	}
}

func TestRunContinuesAfterUnsupportedStdinEOF(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut; _ = inR.Close(); _ = outR.Close() }()
	_ = inW.Close()
	c := &testConn{Reader: bytes.NewBufferString("done"), wait: make(chan struct{}), code: 0, halfCloseErr: tunnel.ErrInputEOFUnsupported}
	go func() {
		for !c.halfClosed.Load() {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(5 * time.Millisecond)
		close(c.wait)
	}()
	code, err := Run(context.Background(), c, &sink{})
	_ = outW.Close()
	if err != nil || code != 0 {
		t.Fatalf("code=%d err=%v", code, err)
	}
}

func TestRunCancellationReturns130AndCloses(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
	}()
	c := &testConn{Reader: bytes.NewBuffer(nil), wait: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	code, err := Run(ctx, c, &sink{})
	if err != nil || code != 130 || !c.closed.Load() {
		t.Fatalf("code=%d err=%v closed=%v", code, err, c.closed.Load())
	}
}

func TestRunSurfacesInputWriteFailure(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() { os.Stdin, os.Stdout = oldIn, oldOut; _ = inR.Close(); _ = outR.Close(); _ = outW.Close() }()
	_, _ = inW.Write([]byte("input"))
	_ = inW.Close()
	c := &testConn{Reader: bytes.NewBuffer(nil), wait: make(chan struct{})}
	code, err := Run(context.Background(), c, failingSink{})
	if code != 1 || err == nil || !strings.Contains(err.Error(), "send terminal input") || !c.closed.Load() {
		t.Fatalf("code=%d err=%v closed=%v", code, err, c.closed.Load())
	}
}

func TestPushSizeUsesReservedRemoteViewport(t *testing.T) {
	conn := &resizeConn{}
	pushSize(conn, func() (uint16, uint16) { return 120, 39 })
	if conn.cols != 120 || conn.rows != 39 {
		t.Fatalf("resize = %dx%d, want 120x39", conn.cols, conn.rows)
	}
}

func TestRunViewerKeepsInputLocalAndDetachesWithoutSignal(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = inR
	defer func() { os.Stdin = old; _ = inR.Close(); _ = inW.Close() }()
	_, _ = inW.Write([]byte("do not forward\x03"))
	c := &testConn{Reader: bytes.NewBufferString("recent"), wait: make(chan struct{})}
	var out bytes.Buffer
	s := &sink{}
	code, err := Run(context.Background(), c, s, WithReadOnlyWhile(func() bool { return true }), WithOutput(&out))
	if err != nil || code != 0 || s.Len() != 0 || c.halfClosed.Load() || !c.closed.Load() {
		t.Fatalf("viewer code=%d err=%v input bytes=%d halfclose=%v", code, err, s.Len(), c.halfClosed.Load())
	}
}

type lockedSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *lockedSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}
func (s *lockedSink) Close() error   { return nil }
func (s *lockedSink) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.buf.String() }

// F3-06: a viewer upgraded to interactive while joined starts sending input without a rejoin;
// what it typed while still a viewer stays local.
func TestRunStartsSendingInputWhenReadOnlyEnds(t *testing.T) {
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = inR
	defer func() { os.Stdin = old; _ = inR.Close(); _ = inW.Close() }()
	var viewer atomic.Bool
	viewer.Store(true)
	c := &testConn{Reader: bytes.NewBufferString(""), wait: make(chan struct{})}
	s := &lockedSink{}
	done := make(chan error, 1)
	go func() {
		_, err := Run(context.Background(), c, s, WithReadOnlyWhile(viewer.Load), WithOutput(io.Discard))
		done <- err
	}()
	_, _ = inW.Write([]byte("while-viewer"))
	time.Sleep(200 * time.Millisecond)
	viewer.Store(false)
	_, _ = inW.Write([]byte("typed"))
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.String(), "typed") {
		if time.Now().After(deadline) {
			t.Fatalf("input after the upgrade never reached the shell: %q", s.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	if strings.Contains(s.String(), "while-viewer") {
		t.Fatalf("input typed as a viewer was forwarded: %q", s.String())
	}
	close(c.wait)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A user's Ctrl-C with no remote exit returns 130 at once; Run no longer waits for an exit that is not coming.
func TestRunExternalCancelReturns130Promptly(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	c := &closeStampConn{testConn: &testConn{Reader: bytes.NewBuffer(nil), wait: make(chan struct{})}, at: make(chan time.Time, 1)}
	cancelled := make(chan time.Time, 1)
	go func() { time.Sleep(20 * time.Millisecond); cancelled <- time.Now(); cancel() }()
	code, err := Run(ctx, c, &sink{})
	// The connection is torn down at once; the remaining wait is the stdin poll interval, not a grace for an exit.
	if took := (<-c.at).Sub(<-cancelled); err != nil || code != 130 || took > 50*time.Millisecond {
		t.Fatalf("code=%d err=%v, conn closed %v after the cancel, want 130 and under 50ms", code, err, took)
	}
}

// closeStampConn records when Run first closes it.
type closeStampConn struct {
	*testConn
	at chan time.Time
}

func (c *closeStampConn) Close() error {
	select {
	case c.at <- time.Now():
	default:
	}
	return c.testConn.Close()
}

// A remote exit that is already in when the caller cancels is the true result, not 130.
func TestRunPrefersAReadyRemoteExitOverCancellation(t *testing.T) {
	inR, inW, _ := os.Pipe()
	outR, outW, _ := os.Pipe()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	defer func() {
		os.Stdin, os.Stdout = oldIn, oldOut
		_ = inR.Close()
		_ = inW.Close()
		_ = outR.Close()
		_ = outW.Close()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &testConn{Reader: bytes.NewBuffer(nil), wait: make(chan struct{}), code: 7}
	close(c.wait)
	time.AfterFunc(20*time.Millisecond, cancel) // the exit is in well before the cancel
	code, err := Run(ctx, c, &sink{})
	if err != nil || code != 7 {
		t.Fatalf("code=%d err=%v, want the remote's 7", code, err)
	}
}
