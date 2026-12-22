package connector

import (
	"context"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// A UDP route on a carrier that fell back to TCP gets a QUIC carrier once UDP works again. The streams open on the TCP
// one go on, and it closes after the last of them.
func TestUDPRouteMovesTheCarrierBackToQUIC(t *testing.T) {
	config := testDataCarrierConfig()
	config.MaximumStreams, config.AcceptBacklog = 8, 8
	var blocked atomic.Bool
	blocked.Store(true)
	var quicDials atomic.Int64
	edges := make(chan *DataCarrier, 8)
	dialer := func(ctx context.Context, request DataCarrierDialRequest) (DataCarrierDialResult, error) {
		if request.Transport == HTTP3 {
			quicDials.Add(1)
			if blocked.Load() {
				return DataCarrierDialResult{}, &TransportDialError{Transport: HTTP3, Err: udpRefused(syscall.EPERM), Fallback: http3FailureFallsBack(ctx, udpRefused(syscall.EPERM))}
			}
		}
		local, remote := net.Pipe()
		edge, err := newTestDataCarrierServer(context.Background(), remote, config, DataCarrierAdmission{Identity: testDataCarrierIdentity(), Authorize: func(context.Context, StreamOpen) error { return nil }})
		if err != nil {
			return DataCarrierDialResult{}, err
		}
		t.Cleanup(func() { _ = edge.Close() })
		edges <- edge
		return DataCarrierDialResult{Link: local, PeerIdentity: request.Identity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, nil
	}
	pool, err := NewDataCarrierPool(context.Background(), DataCarrierPoolConfig{MaximumCarriers: 1, QueueDepth: 2, Preferred: HTTP3, Fallback: HTTP2, EdgeID: "edge-a", FailureDomains: []string{"edge-a"}, Session: testDataCarrierIdentity(), Carrier: config}, dialer)
	if err != nil {
		t.Fatal(err)
	}
	pool.datagramRetry = 20 * time.Millisecond
	t.Cleanup(func() { _ = pool.Close() })
	if err := pool.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	overTCP := <-edges
	edgeSide := edgeOpen(t, overTCP, testDataCarrierStreamOpen("route-a", "held"))
	held, _, err := pool.AcceptStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connectorprotocol.ReadStreamOpen(held); err != nil {
		t.Fatal(err)
	}
	if held.Datagrams() != nil {
		t.Fatal("a TCP carrier claims datagrams")
	}
	held.PreferDatagrams()
	held.PreferDatagrams() // one search per carrier
	for dials := quicDials.Load(); quicDials.Load() < dials+2; {
		time.Sleep(5 * time.Millisecond) // while UDP stays blocked it keeps looking, and the carrier stays
	}
	select {
	case <-overTCP.Done():
		t.Fatal("the TCP carrier closed before there was another")
	default:
	}
	blocked.Store(false)
	select {
	case <-edges:
	case <-time.After(5 * time.Second):
		t.Fatal("no QUIC carrier after UDP came back")
	}
	roundTrip(t, edgeSide, held, "still open")
	_ = edgeSide.Close()
	_ = held.Close()
	select {
	case <-overTCP.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the TCP carrier stayed after its last stream")
	}
	// The edge sees the close a moment before the pool drops the old carrier.
	if !waitForDataCarrier(func() bool { got, _ := pool.SelectedTransport(); return got == HTTP3 }) {
		got, _ := pool.SelectedTransport()
		t.Fatalf("the pool uses %s", got)
	}
}
