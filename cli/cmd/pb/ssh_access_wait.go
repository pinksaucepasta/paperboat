package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

// sshAccessWait bounds how long a stream the machine refuses for want of access is opened again: a machine hears of access
// that was just given a moment after this computer does. The machine decides each time.
const sshAccessWait = 5 * time.Second

// maxSSHOpeningInput is far above what an SSH client sends before the server's first byte (its version line).
const maxSSHOpeningInput = 64 << 10

type sshHalfCloser interface {
	io.ReadWriteCloser
	CloseWrite() error
}

// sshAccessStream is an SSH stream that is opened again while the machine answers "no access" in place of sshd's first
// byte. What the client had sent goes to the new stream; the last refusal reaches the reader as the machine wrote it.
type sshAccessStream struct {
	ctx    context.Context
	cancel context.CancelFunc
	until  time.Time
	open   func(context.Context) (io.ReadWriteCloser, error)
	remote io.Reader // the reader's own; nil until the first byte is in

	mu          sync.Mutex
	conn        sshHalfCloser
	sent        []byte
	inputClosed bool
	settled     bool
	closed      bool
}

// awaitSSHAccess wraps an opened stream; ctx is the connection's setup deadline and bounds only opening it again.
func awaitSSHAccess(ctx context.Context, wait time.Duration, conn io.ReadWriteCloser, open func(context.Context) (io.ReadWriteCloser, error)) io.ReadWriteCloser {
	stream, ok := conn.(sshHalfCloser)
	if !ok {
		return conn
	}
	ctx, cancel := context.WithCancel(ctx)
	return &sshAccessStream{ctx: ctx, cancel: cancel, until: time.Now().Add(wait), open: open, conn: stream}
}

func (s *sshAccessStream) Read(p []byte) (int, error) {
	if s.remote == nil {
		s.remote = s.firstAnswer()
	}
	return s.remote.Read(p)
}

// firstAnswer is the stream from its first byte on, once the machine answers anything but "no access" or time is up.
func (s *sshAccessStream) firstAnswer() io.Reader {
	for delay := 250 * time.Millisecond; ; delay = min(2*delay, time.Second) {
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		remote := bufio.NewReader(conn)
		var refused *managedssh.RefusedError
		if !errors.As(managedssh.ReadRefusal(remote), &refused) {
			s.settle()
			return remote
		}
		if refused.Reason != managedssh.RefusedNoAccess || !s.reopen(delay) {
			s.settle()
			return io.MultiReader(strings.NewReader(streamauth.SSHRefusalPrefix+refused.Reason+"\r\n"), remote)
		}
	}
}

func (s *sshAccessStream) settle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settled, s.sent = true, nil
}

func (s *sshAccessStream) reopen(delay time.Duration) bool {
	if time.Now().Add(delay).After(s.until) {
		return false
	}
	select {
	case <-s.ctx.Done():
		return false
	case <-time.After(delay):
	}
	opened, err := s.open(s.ctx)
	if err != nil {
		return false
	}
	next, ok := opened.(sshHalfCloser)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok || s.closed || len(s.sent) > maxSSHOpeningInput {
		_ = opened.Close()
		return false
	}
	_ = s.conn.Close()
	s.conn = next
	if len(s.sent) > 0 {
		_, _ = next.Write(s.sent) // a failed stream shows at the next read
	}
	if s.inputClosed {
		_ = next.CloseWrite()
	}
	return true
}

func (s *sshAccessStream) Write(p []byte) (int, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return 0, net.ErrClosed
	}
	conn, settled := s.conn, s.settled
	if !settled && len(s.sent) <= maxSSHOpeningInput {
		s.sent = append(s.sent, p...)
	}
	s.mu.Unlock()
	n, err := conn.Write(p)
	if err != nil && !settled {
		return len(p), nil // the machine refused and closed this one; what was sent goes to the next
	}
	return n, err
}

func (s *sshAccessStream) CloseWrite() error {
	s.mu.Lock()
	conn, settled := s.conn, s.settled
	s.inputClosed = true
	s.mu.Unlock()
	if err := conn.CloseWrite(); settled {
		return err
	}
	return nil
}

func (s *sshAccessStream) Close() error {
	s.cancel()
	s.mu.Lock()
	conn := s.conn
	s.closed = true
	s.mu.Unlock()
	return conn.Close()
}
