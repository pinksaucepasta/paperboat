package datacarrier

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func testCarrierIdentity() Identity {
	return Identity{
		AccountID:         "account-a",
		HostID:            "host-a",
		TunnelID:          "tunnel-a",
		ConnectorID:       "connector-a",
		SessionID:         "session-a",
		ProcessGeneration: 7,
		Generation:        11,
	}
}

func testCarrierConfig(maximumStreams int) Config {
	return Config{
		MaximumStreams:       maximumStreams,
		AcceptBacklog:        min(maximumStreams, maxAcceptBacklog),
		QueueDepth:           4,
		StreamWindow:         256 << 10,
		KeepAliveInterval:    20 * time.Millisecond,
		ConnectionWriteLimit: time.Second,
		StreamOpenLimit:      time.Second,
		StreamCloseLimit:     time.Second,
		Identity:             testCarrierIdentity(),
		Authorize: AuthorizerFunc(func(_ context.Context, _ Identity, open StreamOpen) error {
			if open.RouteID != "route-a" {
				return ErrRouteDenied
			}
			return nil
		}),
	}
}

func testStreamOpen(routeID, requestID string) StreamOpen {
	identity := testCarrierIdentity()
	return StreamOpen{
		Protocol:          connectorprotocol.ProtocolName,
		Version:           connectorprotocol.ProtocolVersion,
		AccountID:         identity.AccountID,
		TunnelID:          identity.TunnelID,
		ConnectorID:       identity.ConnectorID,
		SessionID:         identity.SessionID,
		ProcessGeneration: identity.ProcessGeneration,
		Generation:        identity.Generation,
		RouteID:           routeID,
		RequestID:         requestID,
		Kind:              "http",
	}
}

func TestDataCarrierEdgeOpenConnectorAcceptStreamingBody(t *testing.T) {
	edge, connector := dataCarrierPair(t, testCarrierConfig(4))
	open := testStreamOpen("route-a", "request-a")
	edgeStream, err := edge.OpenStream(context.Background(), open)
	if err != nil {
		t.Fatalf("edge open stream: %v", err)
	}
	connectorStream, metadata, err := connector.AcceptStream(context.Background())
	if err != nil {
		t.Fatalf("connector accept stream: %v", err)
	}
	if metadata != open || connectorStream.Open != open {
		t.Fatalf("metadata = %+v, stream metadata = %+v, want %+v", metadata, connectorStream.Open, open)
	}
	const bodySize = 2 << 20
	payload := bytes.Repeat([]byte("edge-stream-body-"), bodySize/len("edge-stream-body-"))
	payload = append(payload, bytes.Repeat([]byte("x"), bodySize-len(payload))...)
	readDone := make(chan struct{})
	var received []byte
	go func() {
		received, _ = io.ReadAll(connectorStream)
		close(readDone)
	}()
	if err := writeAll(edgeStream, payload); err != nil {
		t.Fatalf("write body: %v", err)
	}
	if err := edgeStream.Close(); err != nil {
		t.Fatalf("close edge stream: %v", err)
	}
	select {
	case <-readDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out reading stream body")
	}
	if !bytes.Equal(received, payload) {
		t.Fatalf("received %d bytes, want %d", len(received), len(payload))
	}
	if err := connectorStream.Close(); err != nil {
		t.Fatalf("close connector stream: %v", err)
	}
	if !waitForCarrier(func() bool { return edge.ActiveStreams() == 0 && connector.ActiveStreams() == 0 }) {
		t.Fatalf("stream permit leaked: edge=%d connector=%d", edge.ActiveStreams(), connector.ActiveStreams())
	}
}

func TestDataCarrierRejectsWrongSessionGenerationAndRoute(t *testing.T) {
	edge, _ := dataCarrierPair(t, testCarrierConfig(4))
	wrongSession := testStreamOpen("route-a", "request-session")
	wrongSession.SessionID = "session-other"
	if _, err := edge.OpenStream(context.Background(), wrongSession); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("wrong session error = %v, want identity mismatch", err)
	}
	wrongGeneration := testStreamOpen("route-a", "request-generation")
	wrongGeneration.Generation++
	if _, err := edge.OpenStream(context.Background(), wrongGeneration); !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("wrong generation error = %v, want identity mismatch", err)
	}
	wrongRoute := testStreamOpen("route-other", "request-route")
	if _, err := edge.OpenStream(context.Background(), wrongRoute); !errors.Is(err, ErrRouteDenied) {
		t.Fatalf("wrong route error = %v, want route denied", err)
	}
}

func TestDataCarrierRejectsOversizedPreface(t *testing.T) {
	edge, connector := dataCarrierPair(t, testCarrierConfig(4))
	raw, err := edge.session.OpenStream(context.Background())
	if err != nil {
		t.Fatalf("open raw stream: %v", err)
	}
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], connectorprotocol.MaxStreamOpenBytes)
	if err := writeAll(raw, header[:]); err != nil {
		t.Fatalf("write oversized preface: %v", err)
	}
	_, _, err = connector.AcceptStream(context.Background())
	if !errors.Is(err, connectorprotocol.ErrFrameTooLarge) {
		t.Fatalf("oversized preface error = %v, want frame too large", err)
	}
	_ = raw.Close()
}

func TestDataCarrierOverloadIsBounded(t *testing.T) {
	edge, connector := dataCarrierPair(t, testCarrierConfig(1))
	first, err := edge.OpenStream(context.Background(), testStreamOpen("route-a", "request-first"))
	if err != nil {
		t.Fatalf("open first stream: %v", err)
	}
	accepted, _, err := connector.AcceptStream(context.Background())
	if err != nil {
		t.Fatalf("accept first stream: %v", err)
	}
	started := time.Now()
	if _, err := edge.OpenStream(context.Background(), testStreamOpen("route-a", "request-second")); !errors.Is(err, ErrStreamLimit) {
		t.Fatalf("second stream error = %v, want stream limit", err)
	}
	if waited := time.Since(started); waited < streamPermitWait || waited > 3*streamPermitWait {
		t.Fatalf("full carrier refused after %s, want about %s", waited, streamPermitWait)
	}
	// A permit freed while the next open waits is used instead of refusing it.
	// The connector's side closes first: closing the edge's frees the edge permit at once, and an open sent while
	// the connector still counts the first stream is reset by it.
	go func() { time.Sleep(100 * time.Millisecond); _ = accepted.Close(); _ = first.Close() }()
	third, err := edge.OpenStream(context.Background(), testStreamOpen("route-a", "request-third"))
	if err != nil {
		t.Fatalf("open after a freed permit: %v", err)
	}
	thirdAccepted, _, err := connector.AcceptStream(context.Background())
	if err != nil {
		t.Fatalf("accept third stream: %v", err)
	}
	_ = third.Close()
	_ = thirdAccepted.Close()
	if !waitForCarrier(func() bool { return edge.ActiveStreams() == 0 && connector.ActiveStreams() == 0 }) {
		t.Fatal("overload test leaked stream permits")
	}
}

func TestDataCarrierCancellationAndCloseDoNotLeakOpenOrPing(t *testing.T) {
	edge, connector := dataCarrierPair(t, testCarrierConfig(4))
	openContext, cancelOpen := context.WithTimeout(context.Background(), 20*time.Millisecond)
	pingContext, cancelPing := context.WithTimeout(context.Background(), 20*time.Millisecond)
	openDone := make(chan error, 1)
	pingDone := make(chan error, 1)
	go func() {
		_, err := edge.OpenStream(openContext, testStreamOpen("route-a", "request-canceled"))
		openDone <- err
	}()
	go func() { pingDone <- connector.Ping(pingContext) }()
	time.Sleep(5 * time.Millisecond)
	cancelOpen()
	cancelPing()
	_ = edge.Close()
	_ = connector.Close()
	select {
	case <-openDone:
	case <-time.After(time.Second):
		t.Fatal("canceled open did not return")
	}
	select {
	case <-pingDone:
	case <-time.After(time.Second):
		t.Fatal("canceled ping did not return")
	}
	if edge.ActiveStreams() != 0 || connector.ActiveStreams() != 0 {
		t.Fatalf("active streams after close: edge=%d connector=%d", edge.ActiveStreams(), connector.ActiveStreams())
	}
}

func TestDataCarrierAcceptCancellationLeavesCarrierUsable(t *testing.T) {
	edge, connector := dataCarrierPair(t, testCarrierConfig(4))
	acceptContext, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, _, err := connector.AcceptStream(acceptContext); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("accept error = %v, want deadline exceeded", err)
	}
	edgeStream, err := edge.OpenStream(context.Background(), testStreamOpen("route-a", "request-after-cancel"))
	if err != nil {
		t.Fatalf("open after canceled accept: %v", err)
	}
	connectorStream, _, err := connector.AcceptStream(context.Background())
	if err != nil {
		t.Fatalf("accept after canceled accept: %v", err)
	}
	_ = edgeStream.Close()
	_ = connectorStream.Close()
}

func dataCarrierPair(t *testing.T, config Config) (*Server, *testClient) {
	t.Helper()
	local, remote := net.Pipe()
	edge, err := NewServer(context.Background(), remote, config)
	if err != nil {
		_ = local.Close()
		_ = remote.Close()
		t.Fatalf("new edge server: %v", err)
	}
	connector, err := newTestClient(context.Background(), local, config)
	if err != nil {
		_ = edge.Close()
		_ = local.Close()
		t.Fatalf("new connector client: %v", err)
	}
	t.Cleanup(func() {
		_ = connector.Close()
		_ = edge.Close()
	})
	return edge, connector
}

func writeAll(writer io.Writer, payload []byte) error {
	for len(payload) > 0 {
		written, err := writer.Write(payload)
		if err != nil {
			return err
		}
		if written == 0 {
			return io.ErrShortWrite
		}
		payload = payload[written:]
	}
	return nil
}

// waitForCarrier returns the moment predicate holds; its bound only has to outlast a loaded CI runner.
func waitForCarrier(predicate func() bool) bool {
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if predicate() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return predicate()
}

func TestDataCarrierAuthorizationCausePreservedAndRecovery(t *testing.T) {
	var reject atomic.Bool
	reject.Store(true)
	config := testCarrierConfig(2)
	config.Authorize = AuthorizerFunc(func(context.Context, Identity, StreamOpen) error {
		if reject.Swap(false) {
			return fmt.Errorf("PRIVATE_AUTHORITY: %w", syscall.EACCES)
		}
		return nil
	})
	edge, connector := dataCarrierPair(t, config)
	_, err := edge.OpenStream(t.Context(), testStreamOpen("route-a", "failed"))
	if !errors.Is(err, ErrRouteDenied) || !errors.Is(err, syscall.EACCES) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatalf("authorization cause lost or exposed: %v", err)
	}
	stream, err := edge.OpenStream(t.Context(), testStreamOpen("route-a", "recovered"))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	accepted, _, err := connector.AcceptStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer accepted.Close()
	binding := EndpointConfig{PeerBinding: func(tls.ConnectionState) (Identity, error) {
		return Identity{}, fmt.Errorf("PRIVATE_CERTIFICATE: %w", context.DeadlineExceeded)
	}}
	_, err = bindEndpointPeer(binding, tls.ConnectionState{})
	if !errors.Is(err, ErrCarrierTLS) || !errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("peer binding cause lost or exposed")
	}
}
