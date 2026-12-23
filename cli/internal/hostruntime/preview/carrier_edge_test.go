package preview

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"time"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	sharedprotocol "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

// formatLeaseETag is the test-only lease ETag formatter: production parses this
// exact format (leaseGenerationForID) but no longer formats it.
func formatLeaseETag(id string, generation int64) string {
	return fmt.Sprintf(`"ptv1:%s:%s:%d"`, tunnelv1.Kind, base64.RawURLEncoding.EncodeToString([]byte(id)), generation)
}

// newPreviewEdgeCarrier builds the fake edge end of a carrier pair: a yamux
// server session (the production edge's role) carrying a connector.DataCarrier.
// Tests that accept a stream read its StreamOpen header themselves.
func newPreviewEdgeCarrier(ctx context.Context, link io.ReadWriteCloser, config connector.DataCarrierConfig, identity connector.DataCarrierIdentity) (*connector.DataCarrier, error) {
	config = previewEdgeCarrierConfig(config)
	yamuxConfig := yamux.DefaultConfig()
	yamuxConfig.LogOutput = io.Discard
	yamuxConfig.AcceptBacklog = config.AcceptBacklog
	yamuxConfig.EnableKeepAlive = true
	yamuxConfig.KeepAliveInterval = config.KeepAliveInterval
	yamuxConfig.ConnectionWriteTimeout = config.ConnectionWriteLimit
	yamuxConfig.MaxStreamWindowSize = max(config.StreamWindow, sharedprotocol.DataCarrierMaxStreamWindow)
	yamuxConfig.InitialStreamWindowSize = config.StreamWindow
	yamuxConfig.MaxIncomingStreams = uint32(config.MaximumStreams)
	session, err := yamux.Server(previewEdgeNetConnOf(link), yamuxConfig, nil)
	if err != nil {
		return nil, err
	}
	return connector.NewDataCarrierClientWithSession(ctx, &previewEdgeCarrierSession{session: session}, config, identity)
}

func previewEdgeCarrierConfig(config connector.DataCarrierConfig) connector.DataCarrierConfig {
	defaults := connector.DefaultDataCarrierConfig()
	if config.MaximumStreams == 0 {
		config.MaximumStreams = defaults.MaximumStreams
	}
	if config.AcceptBacklog == 0 {
		config.AcceptBacklog = defaults.AcceptBacklog
	}
	if config.QueueDepth == 0 {
		config.QueueDepth = defaults.QueueDepth
	}
	if config.StreamWindow == 0 {
		config.StreamWindow = defaults.StreamWindow
	}
	if config.KeepAliveInterval == 0 {
		config.KeepAliveInterval = defaults.KeepAliveInterval
	}
	if config.ConnectionWriteLimit == 0 {
		config.ConnectionWriteLimit = defaults.ConnectionWriteLimit
	}
	if config.StreamOpenLimit == 0 {
		config.StreamOpenLimit = defaults.StreamOpenLimit
	}
	if config.StreamCloseLimit == 0 {
		config.StreamCloseLimit = defaults.StreamCloseLimit
	}
	return config
}

// previewEdgeCarrierSession adapts a yamux server session to
// connector.DataCarrierSession, mirroring connector's own yamux session.
type previewEdgeCarrierSession struct{ session *yamux.Session }

func (s *previewEdgeCarrierSession) OpenStream(ctx context.Context) (connector.DataCarrierStreamLink, error) {
	if s == nil || s.session == nil || ctx == nil {
		return nil, connector.ErrInvalidDataCarrierConfig
	}
	stream, err := s.session.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (s *previewEdgeCarrierSession) AcceptStream(ctx context.Context) (connector.DataCarrierStreamLink, error) {
	if s == nil || s.session == nil || ctx == nil {
		return nil, connector.ErrInvalidDataCarrierConfig
	}
	result := make(chan struct {
		stream *yamux.Stream
		err    error
	}, 1)
	go func() {
		stream, err := s.session.AcceptStream()
		result <- struct {
			stream *yamux.Stream
			err    error
		}{stream: stream, err: err}
	}()
	select {
	case opened := <-result:
		if opened.err != nil {
			return nil, opened.err
		}
		return opened.stream, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.session.CloseChan():
		return nil, connector.ErrDataCarrierClosed
	}
}

func (s *previewEdgeCarrierSession) Ping(ctx context.Context) error {
	if s == nil || s.session == nil || ctx == nil {
		return connector.ErrInvalidDataCarrierConfig
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.session.Ping()
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.session.CloseChan():
		return connector.ErrDataCarrierClosed
	}
}

func (s *previewEdgeCarrierSession) Close() error {
	if s == nil || s.session == nil {
		return nil
	}
	return s.session.Close()
}

func (s *previewEdgeCarrierSession) CloseChan() <-chan struct{} {
	if s == nil || s.session == nil {
		return closedPreviewEdgeChan()
	}
	return s.session.CloseChan()
}

func closedPreviewEdgeChan() <-chan struct{} {
	closed := make(chan struct{})
	close(closed)
	return closed
}

type previewEdgeNetConn struct{ io.ReadWriteCloser }

func previewEdgeNetConnOf(link io.ReadWriteCloser) net.Conn {
	if connection, ok := link.(net.Conn); ok {
		return connection
	}
	return &previewEdgeNetConn{link}
}

func (c *previewEdgeNetConn) LocalAddr() net.Addr  { return previewEdgeAddr("local") }
func (c *previewEdgeNetConn) RemoteAddr() net.Addr { return previewEdgeAddr("remote") }
func (c *previewEdgeNetConn) SetDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetDeadline(time.Time) error }); ok {
		return v.SetDeadline(t)
	}
	return nil
}
func (c *previewEdgeNetConn) SetReadDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetReadDeadline(time.Time) error }); ok {
		return v.SetReadDeadline(t)
	}
	return nil
}
func (c *previewEdgeNetConn) SetWriteDeadline(t time.Time) error {
	if v, ok := c.ReadWriteCloser.(interface{ SetWriteDeadline(time.Time) error }); ok {
		return v.SetWriteDeadline(t)
	}
	return nil
}

type previewEdgeAddr string

func (a previewEdgeAddr) Network() string { return "carrier" }
func (a previewEdgeAddr) String() string  { return string(a) }
