package datacarrier

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"syscall"
	"testing"

	yamux "github.com/libp2p/go-yamux/v5"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

type failureRecorder struct {
	mu     sync.Mutex
	events []reporting.LogEvent
}

func (*failureRecorder) LogReporting() bool { return true }
func (r *failureRecorder) CaptureLog(event reporting.LogEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func reportedBy(t *testing.T, run func()) []reporting.LogEvent {
	t.Helper()
	sink := &failureRecorder{}
	stop := logging.Start(sink)
	defer stop()
	run()
	logging.Flush(context.Background())
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return append([]reporting.LogEvent(nil), sink.events...)
}

func TestCarrierFailuresAreOneErrorEventEach(t *testing.T) {
	producer, _, _ := newTestCarrierTelemetry(t)
	open := func(err error) {
		_, _ = producer.Open(context.Background(), StreamInfo{}, func(context.Context) (io.ReadWriteCloser, error) { return nil, err })
	}
	refused := reportedBy(t, func() { open(syscall.ECONNREFUSED) })
	if len(refused) != 1 || refused[0].Projection.Cause != "connection_refused" {
		t.Fatalf("open failure: %+v", refused)
	}
	closed := reportedBy(t, func() {
		local, remote := net.Pipe()
		defer remote.Close()
		stream := producer.WrapStream(context.Background(), &carrierCloseCause{ReadWriteCloser: local, cause: syscall.EIO}, StreamInfo{})
		_ = stream.Close()
		_ = stream.Close()
	})
	if len(closed) != 1 || closed[0].SourceLine == refused[0].SourceLine {
		t.Fatalf("failed stream: %+v", closed)
	}
	quiet := reportedBy(t, func() {
		open(context.Canceled)
		local, remote := net.Pipe()
		defer remote.Close()
		_ = producer.WrapStream(context.Background(), local, StreamInfo{}).Close()
	})
	if len(quiet) != 0 {
		t.Fatalf("cancellation and a clean close are not events: %+v", quiet)
	}
}

func TestCarrierPeerEndIsNoErrorEvent(t *testing.T) {
	producer, _, _ := newTestCarrierTelemetry(t)
	events := reportedBy(t, func() {
		_, _ = producer.Open(context.Background(), StreamInfo{}, func(context.Context) (io.ReadWriteCloser, error) {
			return nil, errors.Join(PeerLabel("transport failed"), &yamux.StreamError{Remote: true})
		})
		local, remote := net.Pipe()
		defer remote.Close()
		_ = producer.WrapStream(context.Background(), &carrierCloseCause{ReadWriteCloser: local, cause: syscall.ECONNRESET}, StreamInfo{}).Close()
	})
	if len(events) != 0 {
		t.Fatalf("the other side's doing was reported: %+v", events)
	}
}
