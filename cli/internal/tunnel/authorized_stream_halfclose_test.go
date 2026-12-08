package tunnel

import (
	"errors"
	"net"
	"syscall"
	"testing"
)

type halfClosingConn struct {
	net.Conn
	halfClosed bool
	err        error
}

func (c *halfClosingConn) CloseWrite() error { c.halfClosed = true; return c.err }

// The daemon's SSH stream is sshStreamConn over cliNativeAuthorizedStream: the client's input EOF must reach the
// carrier stream as a half-close.
func TestAuthorizedSSHStreamForwardsHalfClose(t *testing.T) {
	carrier := &halfClosingConn{}
	connection := &sshStreamConn{ReadWriteCloser: &cliNativeAuthorizedStream{Conn: carrier}}
	if err := connection.CloseWrite(); err != nil || !carrier.halfClosed {
		t.Fatalf("close-write err=%v forwarded=%t", err, carrier.halfClosed)
	}
	carrier.err = syscall.EIO
	if err := connection.CloseWrite(); !errors.Is(err, syscall.EIO) {
		t.Fatalf("a failed half-close was hidden: %v", err)
	}
	plain, peer := net.Pipe()
	defer plain.Close()
	defer peer.Close()
	connection = &sshStreamConn{ReadWriteCloser: &cliNativeAuthorizedStream{Conn: plain}}
	if err := connection.CloseWrite(); !errors.Is(err, ErrInputEOFUnsupported) {
		t.Fatalf("a stream that cannot half-close answered %v", err)
	}
}
