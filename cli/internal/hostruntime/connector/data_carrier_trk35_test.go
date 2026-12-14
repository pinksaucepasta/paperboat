package connector

import (
	"bytes"
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestTRK35ReconnectStormBoundsClientQueueAndCancelsBackpressure(t *testing.T) {
	config := testDataCarrierConfig()
	config.MaximumStreams = 6
	config.AcceptBacklog = 4
	config.QueueDepth = 2
	transport := newTRK35QueueSession(16)
	clientContext, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, err := NewDataCarrierClientWithSession(clientContext, transport, config)
	if err != nil {
		t.Fatal(err)
	}

	links := make([]*trk35QueueLink, 6)
	for index := range links {
		links[index] = newTRK35QueueLink()
		transport.accepts <- links[index]
	}

	waitFor := func(condition func() bool) {
		t.Helper()
		deadline := time.Now().Add(time.Second)
		for !condition() {
			if time.Now().After(deadline) {
				t.Fatal("condition did not become true before bounded timeout")
			}
			time.Sleep(time.Millisecond)
		}
	}
	waitFor(func() bool {
		return len(client.accepted) == config.QueueDepth && transport.acceptCalls.Load() >= int32(config.QueueDepth+1)
	})
	if got := len(client.accepted); got > config.QueueDepth {
		t.Fatalf("accepted queue grew past bound: got %d, max %d", got, config.QueueDepth)
	}
	if got := transport.acceptCalls.Load(); got != int32(config.QueueDepth+1) {
		t.Fatalf("accept loop bypassed backpressure: calls=%d, want %d", got, config.QueueDepth+1)
	}

	// A carrier reconnect/teardown must unblock the publisher which is waiting
	// for queue capacity and close that not-yet-delivered stream.
	if err := client.Close(); err != nil {
		t.Fatal(err)
	}
	waitFor(func() bool { return links[config.QueueDepth].isClosed() })
	if got := len(client.accepted); got > config.QueueDepth {
		t.Fatalf("accepted queue exceeded bound after close: got %d", got)
	}

	// Streams already handed to the bounded queue belong to the consumer. A
	// shutdown test drains those results explicitly, proving that the bounded
	// publisher did not lose ownership or hide an unbounded backlog.
	for index := 0; index < config.QueueDepth; index++ {
		select {
		case result, ok := <-client.accepted:
			if !ok {
				t.Fatalf("accepted queue closed before result %d", index)
			}
			if result.stream == nil {
				t.Fatalf("accepted result %d has no stream: %+v", index, result)
			}
			_ = result.stream.Close()
		case <-time.After(time.Second):
			t.Fatalf("timed out draining accepted result %d", index)
		}
	}
	waitFor(func() bool {
		return links[0].isClosed() && links[1].isClosed() && links[2].isClosed()
	})
}

type trk35QueueLink struct {
	reader    *bytes.Reader
	closed    chan struct{}
	closeOnce sync.Once
	mu        sync.Mutex
}

func newTRK35QueueLink() *trk35QueueLink {
	return &trk35QueueLink{reader: bytes.NewReader(nil), closed: make(chan struct{})}
}

func (l *trk35QueueLink) Read(p []byte) (int, error) {
	if l.isClosed() {
		return 0, net.ErrClosed
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reader.Read(p)
}

func (l *trk35QueueLink) Write(p []byte) (int, error) {
	if l.isClosed() {
		return 0, net.ErrClosed
	}
	return len(p), nil
}

func (l *trk35QueueLink) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return nil
}

func (l *trk35QueueLink) isClosed() bool {
	select {
	case <-l.closed:
		return true
	default:
		return false
	}
}

func (l *trk35QueueLink) SetDeadline(time.Time) error      { return nil }
func (l *trk35QueueLink) SetReadDeadline(time.Time) error  { return nil }
func (l *trk35QueueLink) SetWriteDeadline(time.Time) error { return nil }

var _ DataCarrierStreamLink = (*trk35QueueLink)(nil)

type trk35QueueSession struct {
	accepts     chan DataCarrierStreamLink
	closed      chan struct{}
	closeOnce   sync.Once
	acceptCalls atomic.Int32
}

func newTRK35QueueSession(capacity int) *trk35QueueSession {
	return &trk35QueueSession{accepts: make(chan DataCarrierStreamLink, capacity), closed: make(chan struct{})}
}

func (s *trk35QueueSession) OpenStream(context.Context) (DataCarrierStreamLink, error) {
	return nil, ErrDataCarrierClosed
}

func (s *trk35QueueSession) AcceptStream(ctx context.Context) (DataCarrierStreamLink, error) {
	s.acceptCalls.Add(1)
	select {
	case <-s.closed:
		return nil, ErrDataCarrierClosed
	default:
	}
	select {
	case <-s.closed:
		return nil, ErrDataCarrierClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	case stream := <-s.accepts:
		return stream, nil
	}
}

func (s *trk35QueueSession) Ping(ctx context.Context) error {
	select {
	case <-s.closed:
		return ErrDataCarrierClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *trk35QueueSession) Close() error {
	s.closeOnce.Do(func() { close(s.closed) })
	return nil
}

func (s *trk35QueueSession) CloseChan() <-chan struct{} { return s.closed }

var _ DataCarrierSession = (*trk35QueueSession)(nil)
