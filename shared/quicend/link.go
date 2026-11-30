package quicend

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
)

// settle bounds the wait for a QUIC connection to finish dying. quic-go ends a dying connection's streams (and with
// them an HTTP/3 request's context) before it cancels the connection's own context.
const settle = 250 * time.Millisecond

// Link remembers why the byte link under a multiplexed carrier ended, when that link is one HTTP/3 or HTTP/2
// request. The multiplexer closes its link as soon as it fails, and closing the link closes the request and its
// connection: asked afterwards, the connection only says it was closed locally. So the owner reports every I/O error
// to Observe and calls Seal before it tears anything down.
type Link struct {
	// connection is the QUIC connection's context, whose cause says how it ended; nil without QUIC.
	connection context.Context
	// peerError says whether err is a protocol error of the layer above QUIC (HTTP/3) and, if so, who sent it.
	peerError func(error) (remote, ok bool)

	mu     sync.Mutex
	err    error
	sealed bool
	cause  string
}

func NewLink(connection context.Context, peerError func(error) (remote, ok bool)) *Link {
	return &Link{connection: connection, peerError: peerError}
}

// Observe keeps the first read or write error that this side's own close did not cause.
func (l *Link) Observe(err error) {
	if l == nil || err == nil {
		return
	}
	// quic-go's connection errors also match net.ErrClosed; only a plain close error is this side's own.
	if Cause(err) == "other" && (errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, context.Canceled)) {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.sealed && l.err == nil {
		l.err = err
	}
}

// Seal fixes the cause. Call it before closing anything of the link. requestEnded says that the request under the
// link was already over without this side ending it (a server handler whose request context is done).
func (l *Link) Seal(requestEnded bool) {
	if l == nil {
		return
	}
	l.mu.Lock()
	wait := !l.sealed && requestEnded && l.err == nil && l.connection != nil && l.connection.Err() == nil
	l.mu.Unlock()
	if wait {
		select {
		case <-l.connection.Done():
		case <-time.After(settle):
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.sealed {
		l.cause, l.sealed = l.current(requestEnded), true
	}
}

// Cause is why the link ended, "" while nothing but this side's own close says it did.
func (l *Link) Cause() string {
	if l == nil {
		return ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sealed {
		return l.cause
	}
	return l.current(false)
}

func (l *Link) current(requestEnded bool) string {
	if l.connection != nil && l.connection.Err() != nil {
		return Cause(context.Cause(l.connection))
	}
	if l.err != nil {
		return l.errorCause(l.err)
	}
	if requestEnded {
		return "closed_by_peer"
	}
	return ""
}

// errorCause names a stream's I/O error; "" leaves the naming to the multiplexer's own error.
func (l *Link) errorCause(err error) string {
	if cause := Cause(err); cause != "other" {
		return cause
	}
	if l.peerError != nil {
		if remote, ok := l.peerError(err); ok {
			return side(remote)
		}
	}
	var network net.Error
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	case errors.Is(err, io.EOF):
		return "closed_by_peer"
	case errors.Is(err, syscall.ECONNRESET):
		return "connection_reset"
	case errors.As(err, &network) && network.Timeout():
		return "network_timeout"
	}
	// net/http does not export its HTTP/2 error types.
	switch text := err.Error(); {
	case strings.Contains(text, "GOAWAY"):
		return "closed_by_peer"
	case strings.Contains(text, "stream error"):
		return "stream_reset"
	}
	return ""
}

func side(remote bool) string {
	if remote {
		return "closed_by_peer"
	}
	return "closed_locally"
}
