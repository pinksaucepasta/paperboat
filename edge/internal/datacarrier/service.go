package datacarrier

import (
	"context"
	"sync"
	"time"
)

// ServiceConfig describes the edge listener set for connector-v1 carriers.
// Either transport may be enabled independently; when both are configured
// they share the same authenticated identity and route admission policy while
// remaining separate failure domains.
type ServiceConfig struct {
	Carrier Config
	TCP     *EndpointConfig
	QUIC    *EndpointConfig
	// OnFailure receives content-free HTTP diagnostics and a typed panic marker.
	// Fatal listener errors are returned to Accept for its final lifecycle owner.
	OnFailure func(context.Context, error)
	// RebindInterval is how often a live carrier's machine key is checked against the current admissions. Zero
	// means DefaultRebindInterval.
	RebindInterval time.Duration
}

// DefaultRebindInterval is how often a live carrier's machine key is checked against the current admissions.
const DefaultRebindInterval = 30 * time.Second

// Service owns the real edge carrier listeners. It only publishes a Server
// after the listener has completed mutual TLS/QUIC authentication, canonical
// ALPN negotiation, and exact peer-identity binding. Public ingress may run
// alongside this service because this package does not claim its listener or
// proxy lifecycle.
type Service struct {
	ctx       context.Context
	cancel    context.CancelFunc
	config    Config
	tcp       *TCPMuxListener
	quic      *QUICListener
	accepted  chan *Server
	done      chan struct{}
	once      sync.Once
	closeErr  error
	serversMu sync.Mutex
	servers   map[*Server]struct{}
}

// Accept returns the next authenticated carrier server. Invalid handshakes
// are discarded by the listeners and never reach this boundary.
func (s *Service) Accept(ctx context.Context) (*Server, error) {
	if s == nil || ctx == nil {
		return nil, ErrInvalidEndpoint
	}
	select {
	case server := <-s.accepted:
		if server == nil {
			return nil, ErrCarrierClosed
		}
		return server, nil
	case <-s.done:
		return nil, ErrCarrierClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Close stops listener accepts and closes every carrier owned by the service,
// including servers already returned by Accept. This gives runtime shutdown a
// single leak-free ownership boundary; callers may still close a returned
// server independently.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	s.once.Do(func() {
		close(s.done)
		s.cancel()
		if s.tcp != nil {
			if err := s.tcp.Close(); err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		if s.quic != nil {
			if err := s.quic.Close(); err != nil && s.closeErr == nil {
				s.closeErr = err
			}
		}
		s.serversMu.Lock()
		servers := make([]*Server, 0, len(s.servers))
		for server := range s.servers {
			servers = append(servers, server)
		}
		s.serversMu.Unlock()
		for _, server := range servers {
			_ = server.Close()
		}
	})
	return s.closeErr
}
