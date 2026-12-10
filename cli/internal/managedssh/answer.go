package managedssh

import (
	"io"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// RefuseUnserved tells the client, and the log, why its stream ends before sshd could answer.
func RefuseUnserved(stream io.Writer, reason string, cause error) {
	refuseUnservedBy(stream, reason, cause, time.Now().Add(streamauth.SSHRefusalWriteBound))
}

func refuseUnservedBy(stream io.Writer, reason string, cause error, by time.Time) {
	diagnosticlog.TryWarn("SSH stream ended before its SSH server answered", "reason", reason, "error", cause)
	if err := streamauth.WriteSSHRefusalBy(stream, reason, by); err != nil {
		// The client then sees a stream that ended without a word; say on this side that the line was lost.
		diagnosticlog.TryWarn("SSH refusal line was not delivered", "reason", reason, "error", err)
	}
}

// refusalWait bounds how long an explicit refusal (Host.Serve: sshd unreachable, the session could not begin) waits
// for its line before the stream is closed: the line's write deadline, fixed before the write starts, plus
// refusalGrace. A stream without deadlines is still closed.
var refusalWait = streamauth.SSHRefusalWriteBound

const refusalGrace = 250 * time.Millisecond

// closeRefusalWait bounds the wait of a refusal made by closing the stream (a revocation, an interrupted session):
// a client that does not read must not hold up a revocation, so the close follows within it whether or not the line
// went out.
const closeRefusalWait = 250 * time.Millisecond

// answerStream is the client's stream until sshd's first byte: closing it before then first says why, so a client
// never sees a connection that ends without a word. Prior art: tailscale ssh/tailssh errBanner.
type answerStream struct {
	io.ReadWriteCloser
	reason func() string

	mu       sync.Mutex
	answered bool
	refused  bool
}

func (s *answerStream) refuse(reason string) { s.refuseWithin(reason, refusalWait+refusalGrace) }

func (s *answerStream) refuseWithin(reason string, wait time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answered {
		return
	}
	s.answered, s.refused = true, true
	// The close that follows must come after the line, or the client reads a bare end and can only say the stream
	// closed before sshd answered (P-13: a stopped sshd on a loaded host lost the line behind a 250 ms cap). The write
	// deadline is fixed before the write starts, so a goroutine scheduled late cannot leave its write running past an
	// explicit refusal's wait; the close ends a write still blocked by a client that does not read.
	started := time.Now()
	by := started.Add(refusalWait)
	told := make(chan struct{})
	go func() { defer close(told); refuseUnservedBy(s.ReadWriteCloser, reason, nil, by) }()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-told:
	case <-timer.C:
	}
}

// The lock is not held while writing: Close must be able to unblock a write.
func (s *answerStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	refused := s.refused
	s.answered = true
	s.mu.Unlock()
	if refused {
		return 0, net.ErrClosed
	}
	return s.ReadWriteCloser.Write(p)
}

func (s *answerStream) Close() error {
	s.refuseWithin(s.reason(), closeRefusalWait)
	return s.ReadWriteCloser.Close()
}

func (s *answerStream) CloseWrite() error {
	s.refuseWithin(s.reason(), closeRefusalWait)
	if half, ok := s.ReadWriteCloser.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return nil
}

func (s *answerStream) SetWriteDeadline(deadline time.Time) error {
	if stream, ok := s.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return stream.SetWriteDeadline(deadline)
	}
	return nil
}
