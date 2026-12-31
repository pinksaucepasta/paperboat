package mesh

import (
	"net"
	"sync"
	"time"

	//paperboat:allow-source-policy tailscale-import owner=peer-networking reason=open-flow-liveness
	"tailscale.com/types/key"
)

// peerFlows are this engine's open flows to one peer: how many, and when one last received something.
type peerFlows struct {
	open  int
	heard time.Time
}

// connected reports whether an open flow to peer has ever received something and the peer did not say it is leaving, however
// long it has been silent since: a flow that is dead is closed by its QUIC connection. The process that has the peer's session keeps it
// while it lives (kept): there is one session per peer, and a handshake with another process ends every stream the first still serves.
func (s *Server) connected(peer key.NodePublic) bool {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	flows := s.flows[peer]
	return flows != nil && !flows.heard.IsZero()
}

// hasFlow reports whether a flow to peer is open, heard or not.
func (s *Server) hasFlow(peer key.NodePublic) bool {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	return s.flows[peer] != nil
}

// silence is how long no open flow to peer has received anything; very long without one.
func (s *Server) silence(peer key.NodePublic) time.Duration {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if flows := s.flows[peer]; flows != nil {
		return time.Since(flows.heard)
	}
	return time.Since(time.Time{})
}

// forgetHeard is for a peer that said it is leaving: what it sent last does not hold its session.
func (s *Server) forgetHeard(peer key.NodePublic) {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if flows := s.flows[peer]; flows != nil {
		flows.heard = time.Time{}
	}
}

// heardConn is an open flow to peer that notes when it receives.
type heardConn struct {
	ConnPacketConn
	server *Server
	peer   key.NodePublic
	once   sync.Once
}

func (s *Server) trackFlow(peer key.NodePublic, c ConnPacketConn) *heardConn {
	s.flowsMu.Lock()
	defer s.flowsMu.Unlock()
	if s.flows == nil {
		s.flows = make(map[key.NodePublic]*peerFlows)
	}
	if s.flows[peer] == nil {
		s.flows[peer] = &peerFlows{}
	}
	s.flows[peer].open++
	return &heardConn{ConnPacketConn: c, server: s, peer: peer}
}

func (c *heardConn) note(err error) {
	if err != nil {
		return
	}
	c.server.flowsMu.Lock()
	defer c.server.flowsMu.Unlock()
	if flows := c.server.flows[c.peer]; flows != nil {
		flows.heard = time.Now()
	}
}

func (c *heardConn) Read(b []byte) (int, error) {
	n, err := c.ConnPacketConn.Read(b)
	c.note(err)
	return n, err
}

func (c *heardConn) ReadFrom(b []byte) (int, net.Addr, error) {
	n, from, err := c.ConnPacketConn.ReadFrom(b)
	c.note(err)
	return n, from, err
}

func (c *heardConn) Close() error {
	c.once.Do(func() {
		c.server.flowsMu.Lock()
		defer c.server.flowsMu.Unlock()
		if flows := c.server.flows[c.peer]; flows.open > 1 {
			flows.open--
		} else {
			delete(c.server.flows, c.peer)
		}
	})
	return c.ConnPacketConn.Close()
}
