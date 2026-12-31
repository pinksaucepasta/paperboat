package browserterminal

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/browserbroadcast"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

const (
	websocketWriteLimit = 1 << 20
	websocketWriteWait  = 10 * time.Second
)

// socket is the WebSocket under a wsConn: a page's own, or pb's.
type socket interface {
	state() socketState
	protocol() string
	buffered() int
	send(message []byte) error
	close(code int, reason string)
	release() // no event after this
}

// socketState numbers its values as WebSocket.readyState does.
type socketState int

const socketOpen, socketClosing socketState = 1, 2

type websocketMessage struct {
	data   []byte
	binary bool
}

type wsConn struct {
	socket socket
	waits  bool // receive may wait for the reader: a page's event callback may not, pb's own loop may

	messages   chan websocketMessage
	broadcasts *terminalReceiveQueue
	opened     chan struct{}
	done       chan struct{}
	failure    chan error

	mu            sync.Mutex
	readDeadline  time.Time
	writeDeadline time.Time
	readBuffer    []byte
	readOffset    int
	closeErr      error
	lost          error // the transport failure Read or Write returned first
	openOnce      sync.Once
	doneOnce      sync.Once
	writeMu       sync.Mutex
	fileRecords   atomic.Bool // set by the write loop while it writes a file-transfer request: its records carry the file envelope
	closeOnce     sync.Once
}

func newWSConn(protocols []string, depth int) (*wsConn, error) {
	if len(protocols) != 2 || protocols[0] != websocketSubprotocol {
		return nil, errors.New("invalid encrypted browser subprotocol")
	}
	return &wsConn{messages: make(chan websocketMessage, depth), broadcasts: newTerminalReceiveQueue(), opened: make(chan struct{}), done: make(chan struct{}), failure: make(chan error, 1)}, nil
}

func (connection *wsConn) open() { connection.openOnce.Do(func() { close(connection.opened) }) }

// receive takes one binary message by its envelope byte; copyFrom copies the message after that byte.
func (connection *wsConn) receive(envelope byte, length int, copyFrom func(data []byte) bool) {
	if length > websocketMessageMax {
		connection.fail(errors.New("WebSocket message size is invalid"))
		return
	}
	switch envelope {
	case 1: // encrypted output: checked and reserved before it is allocated and copied
		if length <= 1 || length-1 > browserbroadcast.MaxRecordBytes {
			connection.fail(errors.New("terminal output record size is invalid"))
			return
		}
		if err := connection.broadcasts.copyAndEnqueue(length-1, copyFrom); err != nil {
			connection.fail(err)
		}
	case 2: // the edge dropped output behind a flood
		if length != 1 {
			connection.fail(errors.New("invalid lag notice"))
			return
		}
		connection.broadcasts.markLagged()
	case 0:
		if length == 1 {
			connection.fail(errors.New("empty TLS envelope"))
			return
		}
		data := make([]byte, length-1)
		if !copyFrom(data) {
			connection.fail(errors.New("WebSocket message could not be copied"))
			return
		}
		if connection.waits {
			select {
			case connection.messages <- websocketMessage{data: data, binary: true}:
			case <-connection.done:
			}
			return
		}
		select {
		case connection.messages <- websocketMessage{data: data, binary: true}:
		default:
			connection.fail(errors.New("WebSocket receive queue is full"))
		}
	default:
		connection.fail(errors.New("unknown terminal transport envelope"))
	}
}

func (connection *wsConn) waitOpen(ctx context.Context) error {
	select {
	case <-connection.opened:
		if connection.socket.protocol() != websocketSubprotocol {
			return errors.New("requested encrypted browser subprotocol was not selected")
		}
		return nil
	case <-connection.done:
		return connection.terminalError()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (connection *wsConn) readInitialMessage(ctx context.Context) (websocketMessage, error) {
	select {
	case message := <-connection.messages:
		return message, nil
	case <-connection.done:
		return websocketMessage{}, connection.terminalError()
	case <-ctx.Done():
		return websocketMessage{}, ctx.Err()
	}
}

// failed keeps the first failure of the transport itself.
func (connection *wsConn) failed(err error) {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.lost == nil {
		connection.lost = err
	}
}

func (connection *wsConn) Read(target []byte) (count int, err error) {
	defer func() { connection.failed(err) }()
	if len(target) == 0 {
		return 0, nil
	}
	for {
		connection.mu.Lock()
		if connection.readOffset < len(connection.readBuffer) {
			count := copy(target, connection.readBuffer[connection.readOffset:])
			connection.readOffset += count
			if connection.readOffset == len(connection.readBuffer) {
				connection.readBuffer = nil
				connection.readOffset = 0
			}
			connection.mu.Unlock()
			return count, nil
		}
		deadline := connection.readDeadline
		connection.mu.Unlock()

		// Drain already received data before returning a close error.
		select {
		case message := <-connection.messages:
			if !message.binary {
				return 0, errors.New("terminal transport must use binary WebSocket messages")
			}
			connection.mu.Lock()
			connection.readBuffer = message.data
			connection.readOffset = 0
			connection.mu.Unlock()
			continue
		default:
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, timeoutError{}
		}
		var timer <-chan time.Time
		var stop *time.Timer
		if !deadline.IsZero() {
			stop = time.NewTimer(time.Until(deadline))
			timer = stop.C
		}
		select {
		case message := <-connection.messages:
			if stop != nil {
				stop.Stop()
			}
			if !message.binary {
				return 0, errors.New("terminal transport must use binary WebSocket messages")
			}
			connection.mu.Lock()
			connection.readBuffer = message.data
			connection.readOffset = 0
			connection.mu.Unlock()
		case <-connection.done:
			if stop != nil {
				stop.Stop()
			}
			return 0, connection.terminalError()
		case err := <-connection.failure:
			if stop != nil {
				stop.Stop()
			}
			return 0, err
		case <-timer:
			return 0, timeoutError{}
		}
	}
}

func (connection *wsConn) Write(data []byte) (count int, err error) {
	defer func() { connection.failed(err) }()
	if len(data) == 0 {
		return 0, nil
	}
	if len(data) > websocketMessageMax {
		return 0, errors.New("TLS record exceeds the WebSocket bound")
	}
	connection.writeMu.Lock()
	defer connection.writeMu.Unlock()
	deadline := connection.currentWriteDeadline()
	if deadline.IsZero() {
		deadline = time.Now().Add(websocketWriteWait)
	}
	for connection.socket.state() == socketOpen && connection.socket.buffered() > websocketWriteLimit {
		// Leave can shorten an active write's wait before graceful detach.
		if updated := connection.currentWriteDeadline(); !updated.IsZero() && updated.Before(deadline) {
			deadline = updated
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return 0, timeoutError{}
		}
		delay := 5 * time.Millisecond
		if !deadline.IsZero() && time.Until(deadline) < delay {
			delay = time.Until(deadline)
		}
		//paperboat:allow-source-policy sleep owner=browserterminal reason=bounded-write-backpressure-poll
		time.Sleep(delay)
	}
	if connection.socket.state() != socketOpen {
		return 0, connection.terminalError()
	}
	wrapped := make([]byte, len(data)+1)
	copy(wrapped[1:], data)
	if connection.fileRecords.Load() {
		// The edge cannot read the stream; this marker is how it tells a file upload's records (counted toward the allowance) from typing.
		wrapped[0] = terminalprotocol.BrowserFileEnvelope
	}
	if err := connection.socket.send(wrapped); err != nil {
		return 0, err
	}
	return len(data), nil
}

func (connection *wsConn) Close() error {
	connection.closeOnce.Do(func() {
		if connection.socket.state() < socketClosing {
			connection.socket.close(1000, "closed")
		}
		connection.socket.release()
		connection.finish(net.ErrClosed)
	})
	return nil
}

func (connection *wsConn) LocalAddr() net.Addr { return browserAddr("browser-local") }

func (connection *wsConn) RemoteAddr() net.Addr { return browserAddr("browser-websocket") }

func (connection *wsConn) SetDeadline(deadline time.Time) error {
	connection.mu.Lock()
	connection.readDeadline, connection.writeDeadline = deadline, deadline
	connection.mu.Unlock()
	return nil
}

func (connection *wsConn) SetReadDeadline(deadline time.Time) error {
	connection.mu.Lock()
	connection.readDeadline = deadline
	connection.mu.Unlock()
	return nil
}

func (connection *wsConn) SetWriteDeadline(deadline time.Time) error {
	connection.mu.Lock()
	connection.writeDeadline = deadline
	connection.mu.Unlock()
	return nil
}

func (connection *wsConn) fail(err error) {
	select {
	case connection.failure <- err:
	default:
	}
	connection.finish(err)
	if connection.socket.state() < socketClosing {
		connection.socket.close(1002, "invalid terminal transport")
	}
}

func (connection *wsConn) finish(err error) {
	connection.doneOnce.Do(func() {
		connection.broadcasts.close()
		connection.mu.Lock()
		connection.closeErr = err
		connection.mu.Unlock()
		close(connection.done)
	})
}

func (connection *wsConn) terminalError() error {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.closeErr == nil {
		return io.EOF
	}
	return connection.closeErr
}

func (connection *wsConn) currentWriteDeadline() time.Time {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	return connection.writeDeadline
}

type browserAddr string

func (addr browserAddr) Network() string { return "websocket" }

func (addr browserAddr) String() string { return string(addr) }

type timeoutError struct{}

func (timeoutError) Error() string { return "browser websocket deadline exceeded" }

func (timeoutError) Timeout() bool { return true }

func (timeoutError) Temporary() bool { return true }
