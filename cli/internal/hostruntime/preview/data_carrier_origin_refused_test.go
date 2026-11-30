package preview

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// canary 2026-11-30: a refused app closed the edge's stream with a bare EOF, so edges logged
// "unexpected EOF" and visitors got a generic page. The edge needs the typed 502.
func TestDataCarrierPreviewAnswersRefusedOriginWithTypedFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	identity := testPreviewCarrierIdentity(1)
	pair := newPreviewCarrierPair(t, ctx, identity)
	defer pair.close()
	hub, err := NewDataCarrierPreviewHub(ctx, DataCarrierPreviewHubConfig{Active: pair.active, Identity: identity})
	if err != nil {
		t.Fatal(err)
	}
	defer hub.Close()
	carrier, err := NewDataCarrierPreviewCarrier(DataCarrierPreviewCarrierConfig{
		Hub: hub, Identity: identity,
		DialOrigin: func(context.Context, LeaseTarget) (io.ReadWriteCloser, error) {
			return nil, syscall.ECONNREFUSED
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lease := Lease{ID: "preview_refused", Target: LeaseTarget{Scheme: "http", Address: "127.0.0.1:1"}}
	ready := make(chan struct{})
	go func() {
		_ = carrier.Run(ctx, lease, func(Lease) error { close(ready); return nil })
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("carrier did not become ready")
	}
	opened := pair.openEdgeStream(t, testPreviewStreamOpen(identity, lease.ID, "request_refused"))
	defer opened.Close()
	stream, ok := opened.(io.ReadWriter)
	if !ok {
		t.Fatal("edge stream is not readable")
	}
	_, _ = io.WriteString(stream, "GET / HTTP/1.1\r\nHost: preview.example.test\r\n\r\n")
	response, err := http.ReadResponse(bufio.NewReader(stream), nil)
	if err != nil {
		t.Fatalf("edge read %v, want a typed 502", err)
	}
	if response.StatusCode != http.StatusBadGateway || response.Header.Get(connectorprotocol.OriginFailureHeader) != connectorprotocol.OriginRefused {
		t.Fatalf("response = %d %q", response.StatusCode, response.Header.Get(connectorprotocol.OriginFailureHeader))
	}
}
