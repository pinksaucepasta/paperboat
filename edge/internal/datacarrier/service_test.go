package datacarrier

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestHTTPServiceRequiresAtLeastOneListener(t *testing.T) {
	_, err := NewHTTPService(context.Background(), ServiceConfig{Carrier: testCarrierConfig(1)})
	if !errors.Is(err, ErrInvalidEndpoint) {
		t.Fatalf("empty service error = %v, want invalid endpoint", err)
	}
}

func TestServiceCloseClosesAcceptedCarriers(t *testing.T) {
	clientTLS, serverTLS, _ := testEndpointCertificates(t)
	config := testCarrierConfig(2)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	service, err := NewHTTPService(ctx, ServiceConfig{
		Carrier: config,
		TCP: &EndpointConfig{
			Address: "127.0.0.1:0",
			TLS:     serverTLS,
			PeerBinding: func(state tls.ConnectionState) (Identity, error) {
				if len(state.PeerCertificates) == 0 {
					return Identity{}, errors.New("missing peer certificate")
				}
				return config.Identity, nil
			},
		},
	})
	if err != nil {
		t.Fatalf("new carrier service: %v", err)
	}
	defer service.Close()

	clientTLS.NextProtos = []string{"h2"}
	transport := h2OnlyTransport(clientTLS)
	defer transport.CloseIdleConnections()
	reader, writer := io.Pipe()
	defer writer.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodConnect, "https://"+service.TCPAddr().String()+connectorprotocol.CarrierHTTPPath, reader)
	if err != nil {
		t.Fatal(err)
	}
	response, err := transport.RoundTrip(req)
	if err != nil {
		t.Fatalf("CONNECT carrier service: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("CONNECT status = %d, want 200", response.StatusCode)
	}
	client, err := newTestClient(ctx, &testHTTPLink{Reader: response.Body, Writer: writer}, config)
	if err != nil {
		t.Fatalf("new carrier client: %v", err)
	}
	defer client.Close()

	edge, err := service.Accept(ctx)
	if err != nil {
		t.Fatalf("accept carrier: %v", err)
	}
	defer edge.Close()

	if err := service.Close(); err != nil {
		t.Fatalf("close service: %v", err)
	}
	select {
	case <-edge.Done():
	case <-time.After(time.Second):
		t.Fatal("accepted carrier remained open after service close")
	}
}
