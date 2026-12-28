// Package bandwidth measures successful application I/O once, at its host.
package bandwidth

import (
	"context"
	"net"
	"sync/atomic"
)

type Path struct{ Mode, NodeID string }
type Binding struct {
	AccessSessionID, StreamID, Consumer, PeerAccountID string
	// SessionAccountID is the account the native session proved, online or offline: a refused stream's flow names it.
	SessionAccountID string
	// PeerEndpointID is the endpoint the native session proved; Target is the stream's validated target for the flow
	// log (private port or LAN host:port, ssh login user), else empty.
	PeerEndpointID, Target string
	// Workspace is the one the stream's credential names ("" offline): the flow log never puts connections of two
	// workspaces in one row.
	Workspace string
	// Exit is traffic through this machine as an exit node: its flow names no destination.
	Exit bool
	// Quiet keeps the flow out of the log until Used says the stream reached something worth a row.
	Quiet   bool
	Reverse bool
	// Session ends the stream's flow when it ends (the peer's native session closed); nil when the caller closes it.
	Session context.Context
}

// Carriage says what carried a peer's bytes (tailnet.PeerCarriage).
type Carriage interface {
	// Relayed claims n bytes of one direction and returns how many each relay node carried; the rest went directly.
	Relayed(upload bool, n int64) map[string]int64
	// LastRelay is the relay node the peer's data crosses now, or false when it goes directly.
	LastRelay() (string, bool)
}

// Edge is the Carriage of a stream that reaches the host through its edge.
type Edge struct{}

func (Edge) Relayed(bool, int64) map[string]int64 { return nil }
func (Edge) LastRelay() (string, bool)            { return "", false }

func pathNow(carriage Carriage) Path {
	if carriage == (Edge{}) {
		return Path{Mode: "edge"}
	}
	if node, relayed := carriage.LastRelay(); relayed {
		return Path{Mode: "relay", NodeID: node}
	}
	return Path{Mode: "direct"}
}

type meteredConn struct {
	net.Conn
	recorder *Recorder
	binding  Binding
	carriage Carriage
	flow     *flowEntry  // nil when the stream is not in the flow log
	stop     func() bool // stops the session watch
	ended    atomic.Bool // this stream's end was counted: a row can hold many streams
}

// Wrap meters conn's I/O and opens its flow in the flow log; closing the returned conn ends the flow.
func (r *Recorder) Wrap(conn net.Conn, binding Binding, carriage Carriage) net.Conn {
	if r == nil || conn == nil || carriage == nil {
		return conn
	}
	c := &meteredConn{Conn: conn, recorder: r, binding: binding, carriage: carriage}
	c.flow = r.openFlow(binding, pathNow(carriage))
	if c.flow != nil && binding.Session != nil {
		c.stop = context.AfterFunc(binding.Session, func() { c.end(c.closeReason()) })
	}
	return c
}

func (c *meteredConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.meter(n, !c.binding.Reverse)
	return n, err
}
func (c *meteredConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.meter(n, c.binding.Reverse)
	return n, err
}

// CountPacket meters one UDP packet of the stream's flow that travelled beside it, as a datagram.
func CountPacket(conn net.Conn, n int, upload bool) {
	if c := unwrapMetered(conn); c != nil {
		c.meter(n, upload)
	}
}

func (c *meteredConn) meter(n int, upload bool) {
	if n <= 0 {
		return
	}
	c.count(int64(n), upload)
	c.recorder.hold(c, int64(n), upload, pathNow(c.carriage), flowClock())
}

// count adds n to the flow's own cumulative counter: one atomic add, no lock (the flow outlives the per-minute
// usage counters, which are evicted and expire).
func (c *meteredConn) count(n int64, upload bool) {
	switch {
	case c.flow == nil:
	case upload:
		c.flow.up.Add(n)
	default:
		c.flow.down.Add(n)
	}
}

// closeReason is revoked when the stream's signed scope was withdrawn under it, else closed.
func (c *meteredConn) closeReason() string {
	if scoped, ok := c.Conn.(interface{ Revoked() bool }); ok && scoped.Revoked() {
		return "revoked"
	}
	return "closed"
}

// Close ends the stream's flow.
func (c *meteredConn) Close() error {
	reason := c.closeReason()
	err := c.Conn.Close()
	if c.flow != nil {
		if c.stop != nil {
			c.stop()
		}
		c.end(reason)
	}
	return err
}

// end ends this stream's part of its flow, once.
func (c *meteredConn) end(reason string) {
	if c.ended.CompareAndSwap(false, true) {
		c.recorder.endFlow(c.flow, reason)
	}
}

// Used logs a Quiet stream's flow: it reached something that belongs in the log.
func Used(conn net.Conn) {
	if c := unwrapMetered(conn); c != nil && c.flow != nil {
		c.recorder.showFlow(c.flow)
	}
}

// Preserve half-close semantics used by SSH and TCP forwarding.
func (c *meteredConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return nil
}
func (c *meteredConn) CloseRead() error {
	if half, ok := c.Conn.(interface{ CloseRead() error }); ok {
		return half.CloseRead()
	}
	return nil
}
