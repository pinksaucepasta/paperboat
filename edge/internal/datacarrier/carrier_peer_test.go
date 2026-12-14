package datacarrier

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

// testClient is a test-only host peer for Server tests: the production host
// client lives in the CLI connector, so these tests drive the peer side of
// the wire protocol directly from the live Session and preface helpers. It
// accepts edge-opened streams (validating identity and route like the host
// does) and opens host-initiated streams.
type testClient struct {
	ctx       context.Context
	cancel    context.CancelFunc
	session   Session
	config    Config
	accepted  chan acceptResult
	done      chan struct{}
	closeOnce sync.Once
	closeErr  error
	active    atomic.Int64
}

func newTestClient(ctx context.Context, link io.ReadWriteCloser, config Config) (*testClient, error) {
	if ctx == nil || link == nil {
		return nil, ErrInvalidConfig
	}
	config = config.withDefaults()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	session, err := newYamuxSession(link, config, true)
	if err != nil {
		_ = link.Close()
		return nil, err
	}
	return newTestClientWithSession(ctx, session, config)
}

func newTestClientWithSession(ctx context.Context, session Session, config Config) (*testClient, error) {
	if ctx == nil || session == nil {
		return nil, ErrInvalidConfig
	}
	config = config.withDefaults()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	clientContext, cancel := context.WithCancel(ctx)
	client := &testClient{
		ctx: clientContext, cancel: cancel, session: session, config: config,
		accepted: make(chan acceptResult, config.QueueDepth), done: make(chan struct{}),
	}
	go client.acceptLoop()
	return client, nil
}

func (c *testClient) acceptLoop() {
	defer safego.Report()
	defer close(c.accepted)
	for {
		raw, err := c.session.AcceptStream(c.ctx)
		if err != nil {
			if !c.closed() {
				c.shutdown(err)
			}
			return
		}
		c.active.Add(1)
		deadline := time.Now().Add(c.config.StreamOpenLimit)
		if err := raw.SetReadDeadline(deadline); err != nil {
			_ = raw.Close()
			c.release()
			c.publish(acceptResult{err: carrierFailure{sentinel: ErrInvalidPreface, cause: err}})
			continue
		}
		open, err := connectorprotocol.ReadStreamOpen(raw)
		_ = raw.SetReadDeadline(time.Time{})
		if err == nil && !c.config.Identity.matches(open) {
			err = ErrIdentityMismatch
		}
		if err == nil {
			admissionContext, cancel := context.WithTimeout(c.ctx, c.config.StreamOpenLimit)
			err = c.config.Authorize.AuthorizeStream(admissionContext, c.config.Identity, open)
			cancel()
			if err != nil {
				err = carrierFailure{sentinel: ErrRouteDenied, cause: err}
			}
		}
		if err != nil {
			_ = raw.Close()
			c.release()
			c.publish(acceptResult{err: err})
			continue
		}
		stream := wrapStream(raw, context.Background(), c.release, open)
		c.publish(acceptResult{stream: stream, open: open})
	}
}

func (c *testClient) publish(result acceptResult) {
	select {
	case c.accepted <- result:
	case <-c.done:
		if result.stream != nil {
			_ = result.stream.Close()
		}
	}
}

func (c *testClient) AcceptStream(ctx context.Context) (*Stream, StreamOpen, error) {
	if c == nil || ctx == nil {
		return nil, StreamOpen{}, ErrInvalidConfig
	}
	if c.closed() {
		return nil, StreamOpen{}, ErrCarrierClosed
	}
	select {
	case result, ok := <-c.accepted:
		if !ok {
			return nil, StreamOpen{}, ErrCarrierClosed
		}
		return result.stream, result.open, result.err
	case <-c.done:
		return nil, StreamOpen{}, ErrCarrierClosed
	case <-ctx.Done():
		return nil, StreamOpen{}, ctx.Err()
	}
}

func (c *testClient) OpenStream(ctx context.Context, open StreamOpen) (*Stream, error) {
	if c == nil || ctx == nil {
		return nil, ErrInvalidConfig
	}
	if c.closed() {
		return nil, ErrCarrierClosed
	}
	if err := open.Validate(); err != nil {
		return nil, carrierFailure{sentinel: ErrInvalidPreface, cause: err}
	}
	if !c.config.Identity.matches(open) {
		return nil, ErrIdentityMismatch
	}
	if err := c.config.Authorize.AuthorizeStream(ctx, c.config.Identity, open); err != nil {
		return nil, carrierFailure{sentinel: ErrRouteDenied, cause: err}
	}
	raw, err := c.session.OpenStream(ctx)
	if err != nil {
		if c.closed() {
			return nil, ErrCarrierClosed
		}
		return nil, err
	}
	c.active.Add(1)
	if err := writeStreamOpen(ctx, raw, open, c.config.StreamOpenLimit); err != nil {
		_ = raw.Close()
		c.release()
		return nil, err
	}
	return wrapStream(raw, ctx, c.release, open), nil
}

func (c *testClient) Ping(ctx context.Context) error {
	if c == nil || c.session == nil || ctx == nil {
		return ErrInvalidConfig
	}
	if c.closed() {
		return ErrCarrierClosed
	}
	err := c.session.Ping(ctx)
	if err != nil && c.closed() {
		return ErrCarrierClosed
	}
	return err
}

func (c *testClient) ActiveStreams() int {
	if c == nil || c.closed() {
		return 0
	}
	if active := c.active.Load(); active > 0 {
		return int(active)
	}
	return 0
}

func (c *testClient) release() { c.active.Add(-1) }

func (c *testClient) Close() error {
	if c == nil {
		return nil
	}
	c.shutdown(nil)
	return c.closeErr
}

func (c *testClient) shutdown(err error) {
	c.closeOnce.Do(func() {
		c.closeErr = err
		close(c.done)
		c.cancel()
		_ = c.session.Close()
	})
}

func (c *testClient) closed() bool {
	if c == nil || c.done == nil {
		return true
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}
