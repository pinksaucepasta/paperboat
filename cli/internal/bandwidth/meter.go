// Package bandwidth measures successful application I/O once, at its host.
package bandwidth

import (
	"context"
	"net"

	"github.com/pinksaucepasta/paperboat/shared/serverclock"
)

type Path struct{ Mode, NodeID string }
type Binding struct {
	AccessSessionID, StreamID, Consumer, PeerAccountID string
	// PeerEndpointID is the endpoint the native session proved; Target is the stream's validated target for the flow
	// log (private_tcp port, private_http route id, ssh login user), else empty.
	PeerEndpointID, Target string
	Reverse                bool
	// Session ends the stream's flow when it ends (the peer's native session closed); nil when the caller closes it.
	Session context.Context
}
type Observer func(string) Path

type meteredConn struct {
	net.Conn
	recorder *Recorder
	binding  Binding
	observe  Observer
	flow     *flowEntry  // nil when the stream is not in the flow log
	stop     func() bool // stops the session watch
}

// Wrap meters conn's I/O and opens its flow in the flow log; closing the returned conn ends the flow.
func (r *Recorder) Wrap(conn net.Conn, binding Binding, observe Observer) net.Conn {
	if r == nil || conn == nil || observe == nil {
		return conn
	}
	c := &meteredConn{Conn: conn, recorder: r, binding: binding, observe: observe}
	path := observe("download")
	c.flow = r.openFlow(binding, samePath(path, path))
	if c.flow != nil && binding.Session != nil {
		c.stop = context.AfterFunc(binding.Session, func() { r.endFlow(c.flow, "closed") })
	}
	return c
}

func samePath(before, after Path) Path {
	if before != after {
		return Path{Mode: "unknown"}
	}
	if before.Mode != "direct" && before.Mode != "relay" && before.Mode != "edge" {
		return Path{Mode: "unknown"}
	}
	if before.Mode == "direct" {
		before.NodeID = ""
	}
	return before
}

func (c *meteredConn) Read(p []byte) (int, error) {
	direction := "upload"
	if c.binding.Reverse {
		direction = "download"
	}
	before := c.observe(direction)
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.count(int64(n), !c.binding.Reverse)
		c.recorder.add(c.binding, samePath(before, c.observe(direction)), int64(n), !c.binding.Reverse, serverclock.Now().UTC(), c.flow)
	}
	return n, err
}
func (c *meteredConn) Write(p []byte) (int, error) {
	direction := "download"
	if c.binding.Reverse {
		direction = "upload"
	}
	before := c.observe(direction)
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.count(int64(n), c.binding.Reverse)
		c.recorder.add(c.binding, samePath(before, c.observe(direction)), int64(n), c.binding.Reverse, serverclock.Now().UTC(), c.flow)
	}
	return n, err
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

// Close ends the stream's flow: revoked when its signed scope was withdrawn under it, else closed.
func (c *meteredConn) Close() error {
	reason := "closed"
	if scoped, ok := c.Conn.(interface{ Revoked() bool }); ok && scoped.Revoked() {
		reason = "revoked"
	}
	err := c.Conn.Close()
	if c.flow != nil {
		if c.stop != nil {
			c.stop()
		}
		c.recorder.endFlow(c.flow, reason)
	}
	return err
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
