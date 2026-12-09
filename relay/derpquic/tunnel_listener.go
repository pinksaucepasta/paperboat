package derpquic

import (
	"errors"
	"net"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/carriertunnel"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// tunnelPreambleTimeout bounds how long a tunnel connection may take to name its client: the edge writes the
// preamble as its first bytes, so anything slower is not the edge.
const tunnelPreambleTimeout = 2 * time.Second

// NewTunnelListener accepts the co-located edge's carrier-tunnel connections (shared/carriertunnel, to=relay).
// Each starts with the outer client's address, which becomes the connection's RemoteAddr, so the pre-grant limit
// (admitPreGrant) and the logs see the real client, not the edge. Only loopback peers are accepted. The caller
// serves the result with tls.NewListener and the relay's WSS TLS config: the client's pinned mTLS runs inside.
func NewTunnelListener(l net.Listener) net.Listener {
	t := &tunnelListener{Listener: l, accepted: make(chan tunnelAccept), closed: make(chan struct{})}
	go t.run()
	return t
}

type tunnelListener struct {
	net.Listener
	accepted  chan tunnelAccept
	closed    chan struct{}
	closeOnce sync.Once
}

type tunnelAccept struct {
	conn net.Conn
	err  error
}

// tunnelConn is a tunnel connection that reports the outer client as its remote address.
type tunnelConn struct {
	net.Conn
	client net.Addr
}

func (c tunnelConn) RemoteAddr() net.Addr { return c.client }

func (t *tunnelListener) run() {
	defer safego.Report()
	for {
		c, err := t.Listener.Accept()
		if err != nil {
			// The server decides whether to retry; a closed listener ends the loop.
			select {
			case t.accepted <- tunnelAccept{err: err}:
			case <-t.closed:
				return
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go t.admit(c)
	}
}

// admit reads the preamble off its own goroutine, so one slow connection never holds up the others.
func (t *tunnelListener) admit(c net.Conn) {
	defer safego.Report()
	peer, ok := c.RemoteAddr().(*net.TCPAddr)
	if !ok || !peer.IP.IsLoopback() {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(tunnelPreambleTimeout))
	client, err := carriertunnel.ReadPreamble(c)
	if err != nil || c.SetReadDeadline(time.Time{}) != nil {
		_ = c.Close()
		return
	}
	select {
	case t.accepted <- tunnelAccept{conn: tunnelConn{Conn: c, client: net.TCPAddrFromAddrPort(client)}}:
	case <-t.closed:
		_ = c.Close()
	}
}

func (t *tunnelListener) Accept() (net.Conn, error) {
	select {
	case a := <-t.accepted:
		return a.conn, a.err
	case <-t.closed:
		return nil, net.ErrClosed
	}
}

func (t *tunnelListener) Close() error {
	err := net.ErrClosed
	t.closeOnce.Do(func() { close(t.closed); err = t.Listener.Close() })
	return err
}
