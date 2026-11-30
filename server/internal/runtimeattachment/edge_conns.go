package runtimeattachment

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

// EdgeWriteTimeout bounds every write on a connection to an edge. A frozen edge (a paused process whose
// kernel still ACKs with a zero window) never drains its receive buffer, so a write blocks forever;
// with this deadline it fails and the transport drops the connection.
const EdgeWriteTimeout = 5 * time.Second

type avoidEdgesKey struct{}

// WithAvoidEdges asks dials made with ctx to try other edges than these ingress addresses first: they
// failed an earlier attempt of the same request. They are still used when no other edge is left.
func WithAvoidEdges(ctx context.Context, addresses []string) context.Context {
	return context.WithValue(ctx, avoidEdgesKey{}, append([]string(nil), addresses...))
}

// OrderAvoided moves the edges WithAvoidEdges named to the end, keeping the order otherwise.
func OrderAvoided(ctx context.Context, edges []EdgeCandidate) []EdgeCandidate {
	avoid, _ := ctx.Value(avoidEdgesKey{}).([]string)
	if len(avoid) == 0 {
		return edges
	}
	avoided := func(address string) bool {
		for _, a := range avoid {
			if a == address {
				return true
			}
		}
		return false
	}
	out := make([]EdgeCandidate, 0, len(edges))
	var later []EdgeCandidate
	for _, edge := range edges {
		if avoided(edge.Address) {
			later = append(later, edge)
		} else {
			out = append(out, edge)
		}
	}
	return append(out, later...)
}

// EdgeConns tracks the open connections an EdgeDialer made to runtime hosts, so connections to an edge
// that no longer serves the host (removed, draining, carrier gone) can be closed before a pooled
// connection is reused. The zero value is ready to use.
type EdgeConns struct {
	mu    sync.Mutex
	conns map[string]map[*edgeConn]struct{} // runtime host to open connections
}

func (c *EdgeConns) add(conn *edgeConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conns == nil {
		c.conns = map[string]map[*edgeConn]struct{}{}
	}
	set := c.conns[conn.host]
	if set == nil {
		set = map[*edgeConn]struct{}{}
		c.conns[conn.host] = set
	}
	set[conn] = struct{}{}
}

func (c *EdgeConns) remove(conn *edgeConn) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if set := c.conns[conn.host]; set != nil {
		delete(set, conn)
		if len(set) == 0 {
			delete(c.conns, conn.host)
		}
	}
}

// closeExcept closes the host's connections whose edge address is not in keep, and returns how many.
func (c *EdgeConns) closeExcept(host string, keep []EdgeCandidate) int {
	c.mu.Lock()
	var stale []*edgeConn
	for conn := range c.conns[host] {
		ok := false
		for _, edge := range keep {
			if edge.Address == conn.edge {
				ok = true
				break
			}
		}
		if !ok {
			stale = append(stale, conn)
		}
	}
	c.mu.Unlock()
	for _, conn := range stale {
		_ = conn.Close()
	}
	return len(stale)
}

// edgeConn is a connection to one edge for one runtime host. Every write has EdgeWriteTimeout.
type edgeConn struct {
	net.Conn
	host, edge string
	owner      *EdgeConns
	once       sync.Once
}

func (c *edgeConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(EdgeWriteTimeout))
	return c.Conn.Write(p)
}

func (c *edgeConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() {
		if c.owner != nil {
			c.owner.remove(c)
		}
	})
	return err
}

// Prune closes the tracked connections to host whose edge is no longer one that can serve it now, so
// the HTTP transport cannot reuse them. It returns how many it closed. Other hosts are left alone.
func (d EdgeDialer) Prune(ctx context.Context, host string) (int, error) {
	if d.Conns == nil {
		return 0, nil
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	runtimeHost, edges, err := d.edges(ctx, host)
	if err != nil || !runtimeHost {
		return 0, err
	}
	return d.Conns.closeExcept(host, edges), nil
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
