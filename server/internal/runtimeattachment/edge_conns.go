package runtimeattachment

import (
	"net"
	"net/http"
	"time"
)

// EdgeWriteTimeout bounds every write on a connection to an edge. A frozen edge (a paused process whose
// kernel still ACKs with a zero window) never drains its receive buffer, so a write blocks forever;
// with this deadline it fails and the transport drops the connection.
const EdgeWriteTimeout = 5 * time.Second

// edgeConn is a connection to an edge. Every write has EdgeWriteTimeout.
type edgeConn struct{ net.Conn }

func (c edgeConn) Write(p []byte) (int, error) {
	_ = c.SetWriteDeadline(time.Now().Add(EdgeWriteTimeout))
	return c.Conn.Write(p)
}

// ConfigureEdgeHealth makes a pooled connection to an edge fail fast when the edge stops reading:
// HTTP/2 pings a connection that has read nothing for a while and bounds every frame write; on
// HTTP/1 every write is bounded by the dialer (EdgeWriteTimeout). No response-header timeout: some
// helper operations legitimately answer late, and callers bound those with contexts.
func ConfigureEdgeHealth(transport *http.Transport) {
	transport.TLSHandshakeTimeout = 5 * time.Second
	transport.IdleConnTimeout = 30 * time.Second
	transport.HTTP2 = &http.HTTP2Config{SendPingTimeout: 5 * time.Second, PingTimeout: 3 * time.Second, WriteByteTimeout: EdgeWriteTimeout}
}
