package server

import "net"

// revocableConn tells the flow log why its stream ended: bandwidth's close reason is revoked when the conn under the
// meter reports Revoked, here the stream's own authority (a private access lease, a terminal authorization).
type revocableConn struct {
	net.Conn
	revoked func() bool
}

func (c revocableConn) Revoked() bool { return c.revoked() }

// Preserve half-close for the meter above, which forwards it to this conn.
func (c revocableConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return nil
}
func (c revocableConn) CloseRead() error {
	if half, ok := c.Conn.(interface{ CloseRead() error }); ok {
		return half.CloseRead()
	}
	return nil
}
