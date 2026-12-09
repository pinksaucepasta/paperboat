package managedssh

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// slowStream takes delay to accept a write (a loaded host, a send side waiting on the peer) and records what was
// written before it was closed.
type slowStream struct {
	delay   time.Duration
	release chan struct{} // when set, a write waits for it instead of delay

	mu      sync.Mutex
	written strings.Builder
	closed  bool
}

func (s *slowStream) Read([]byte) (int, error) { select {} }
func (s *slowStream) Write(p []byte) (int, error) {
	if s.release != nil {
		<-s.release
	} else {
		time.Sleep(s.delay)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, errClosedForTest
	}
	return s.written.Write(p)
}
func (s *slowStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

type closedForTest struct{}

func (closedForTest) Error() string { return "closed" }

var errClosedForTest error = closedForTest{}

// P-13: with sshd stopped the host refuses the stream with one line, then closes it. A refusal write that took longer
// than 250 ms was abandoned and the close ended it, so the client read a bare end ("closed before its SSH server
// answered ... run pb doctor") instead of "check that sshd is running". The close now waits for the line.
func TestRefusalLineIsWrittenBeforeTheCloseOnASlowStream(t *testing.T) {
	stream := &slowStream{delay: 600 * time.Millisecond}
	answer := &answerStream{ReadWriteCloser: stream, reason: func() string { return RefusedServerClosed }}
	answer.refuse(RefusedServerUnreachable)
	_ = answer.Close()
	stream.mu.Lock()
	defer stream.mu.Unlock()
	if got, want := stream.written.String(), streamauth.SSHRefusalPrefix+RefusedServerUnreachable+"\r\n"; got != want {
		t.Fatalf("written before the close: %q, want the refusal line %q", got, want)
	}
}

// A client that never reads cannot hold an explicit refusal past its write bound, nor a close (a revocation) past
// closeRefusalWait.
func TestRefusalWaitIsBounded(t *testing.T) {
	for _, test := range []struct {
		name  string
		end   func(*answerStream)
		bound time.Duration
	}{
		{"explicit refusal", func(a *answerStream) { a.refuse(RefusedServerUnreachable) }, refusalWait + refusalGrace},
		{"close", func(a *answerStream) { _ = a.Close() }, closeRefusalWait},
	} {
		stream := &slowStream{release: make(chan struct{})}
		answer := &answerStream{ReadWriteCloser: stream, reason: func() string { return RefusedNoAccess }}
		started := time.Now()
		done := make(chan struct{})
		go func() { defer close(done); test.end(answer) }()
		select {
		case <-done:
		case <-time.After(test.bound + 5*time.Second):
			t.Fatalf("%s: blocked on a write that never finished", test.name)
		}
		if elapsed := time.Since(started); elapsed < test.bound-50*time.Millisecond || elapsed > test.bound+2*time.Second {
			t.Fatalf("%s: returned after %v, want about %v", test.name, elapsed, test.bound)
		}
		close(stream.release)
	}
}
