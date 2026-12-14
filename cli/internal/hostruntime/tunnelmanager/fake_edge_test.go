package tunnelmanager

import (
	"context"
	"io"
	"net"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	sharedprotocol "github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// fakeEdgeSession adapts a yamux server session to connector.DataCarrierSession, mirroring
// connector's own yamux session wrapper (data_carrier_yamux.go).
type fakeEdgeSession struct {
	session *yamux.Session
}

func (s fakeEdgeSession) OpenStream(ctx context.Context) (connector.DataCarrierStreamLink, error) {
	if s.session == nil || ctx == nil {
		return nil, connector.ErrInvalidDataCarrierConfig
	}
	stream, err := s.session.OpenStream(ctx)
	if err != nil {
		return nil, err
	}
	return stream, nil
}

func (s fakeEdgeSession) AcceptStream(ctx context.Context) (connector.DataCarrierStreamLink, error) {
	if s.session == nil || ctx == nil {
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

func (s fakeEdgeSession) Ping(ctx context.Context) error {
	if s.session == nil || ctx == nil {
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

func (s fakeEdgeSession) Close() error { return s.session.Close() }

func (s fakeEdgeSession) CloseChan() <-chan struct{} { return s.session.CloseChan() }

// newFakeEdgeCarrier builds the edge end of a carrier pair for tunnelmanager tests. Production's
// connector.NewDataCarrierServer was deleted with the cli-side server role (the server carrier now
// lives in the edge module); the tests rebuild that peer on the live client-with-session constructor
// over a real yamux server session, with the same session settings connector uses for its yamux
// sessions. The forwarder under test is the host end, which dials through the prepared pool.
func newFakeEdgeCarrier(ctx context.Context, link net.Conn, config connector.DataCarrierConfig, identity connector.DataCarrierIdentity) (*connector.DataCarrier, error) {
	if ctx == nil || link == nil {
		return nil, connector.ErrInvalidDataCarrierConfig
	}
	defaults := connector.DefaultDataCarrierConfig()
	if config.AcceptBacklog == 0 {
		config.AcceptBacklog = defaults.AcceptBacklog
	}
	if config.KeepAliveInterval == 0 {
		config.KeepAliveInterval = defaults.KeepAliveInterval
	}
	if config.ConnectionWriteLimit == 0 {
		config.ConnectionWriteLimit = defaults.ConnectionWriteLimit
	}
	if config.StreamWindow == 0 {
		config.StreamWindow = defaults.StreamWindow
	}
	if config.MaximumStreams == 0 {
		config.MaximumStreams = defaults.MaximumStreams
	}
	yamuxConfig := yamux.DefaultConfig()
	yamuxConfig.LogOutput = io.Discard
	yamuxConfig.AcceptBacklog = config.AcceptBacklog
	yamuxConfig.EnableKeepAlive = true
	yamuxConfig.KeepAliveInterval = config.KeepAliveInterval
	yamuxConfig.ConnectionWriteTimeout = config.ConnectionWriteLimit
	yamuxConfig.MaxStreamWindowSize = max(config.StreamWindow, sharedprotocol.DataCarrierMaxStreamWindow)
	yamuxConfig.InitialStreamWindowSize = config.StreamWindow
	yamuxConfig.MaxIncomingStreams = uint32(config.MaximumStreams)
	session, err := yamux.Server(link, yamuxConfig, nil)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	return connector.NewDataCarrierClientWithSession(ctx, fakeEdgeSession{session: session}, config, identity)
}
