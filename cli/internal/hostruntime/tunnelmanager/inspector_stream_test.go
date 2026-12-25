package tunnelmanager

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hoststate"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type authenticatedInspectorStub struct{ calls int }

func (s *authenticatedInspectorStub) ServeAuthenticatedHTTP(w http.ResponseWriter, r *http.Request) {
	s.calls++
	if r.Header.Get("X-Paperboat-Inspector-Grant") != "iat_test" {
		http.Error(w, "denied", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"records":[]}`)
}

func TestServeInspectorStreamDispatchesOnlyInspectorHTTP(t *testing.T) {
	edge, daemon := net.Pipe()
	defer edge.Close()
	defer daemon.Close()
	service := &authenticatedInspectorStub{}
	open := connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: "account_1", TunnelID: "tunnel_1", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 1, Generation: 1, RouteID: "route_1", RequestID: "request_1", Kind: connectorprotocol.InspectorHTTP}
	done := make(chan error, 1)
	go func() {
		err := ServeInspectorStream(context.Background(), daemon, open, service)
		_ = daemon.Close()
		done <- err
	}()
	request, _ := http.NewRequest(http.MethodGet, "http://paperboatd.local/v1/inspector/records?kind=tunnel&resource=tunnel_1&route=route_1", nil)
	request.Header.Set("X-Paperboat-Inspector-Grant", "iat_test")
	if err := request.Write(edge); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(bufio.NewReader(edge), request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || service.calls != 1 {
		t.Fatalf("status=%d calls=%d", response.StatusCode, service.calls)
	}
	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	bad := open
	bad.Kind = "http"
	if err := ServeInspectorStream(context.Background(), nilStream{}, bad, service); err != ErrInspectorStreamInvalid {
		t.Fatalf("wrong-kind error=%v", err)
	}
}

type blockingInspector struct{ started chan struct{} }

func (s blockingInspector) ServeAuthenticatedHTTP(_ http.ResponseWriter, r *http.Request) {
	s.started <- struct{}{}
	<-r.Context().Done()
}

// One tunnel answers at most 16 inspector requests at a time on a carrier; one more is closed.
func TestOriginStreamForwarderBoundsInspectorStreams(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	identity := connector.DataCarrierIdentity{AccountID: "account_01", HostID: "host_01", TunnelID: "tunnel_01", ConnectorID: "connector_01", SessionID: "session_01", ProcessGeneration: 1, Generation: 1}
	config := connector.DefaultDataCarrierPoolConfig()
	config.MaximumCarriers, config.FailureDomains, config.Session = 1, []string{"edge-a"}, identity
	var edge *connector.DataCarrier
	prepared, err := connector.PrepareDataCarrierRequest(ctx, connector.DataCarrierPrepareRequest{Identity: identity, Config: config, Dialer: func(_ context.Context, request connector.DataCarrierDialRequest) (connector.DataCarrierDialResult, error) {
		local, remote := net.Pipe()
		var createErr error
		edge, createErr = newFakeEdgeCarrier(ctx, remote, config.Carrier, identity)
		return connector.DataCarrierDialResult{Link: local, PeerIdentity: identity, Transport: request.Transport, EdgeID: request.EdgeID, FailureDomain: request.FailureDomain}, createErr
	}})
	if err != nil {
		t.Fatal(err)
	}
	active, err := prepared.Activate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close(context.Background())
	defer edge.Close()
	service := blockingInspector{started: make(chan struct{}, maximumInspectorStreams+1)}
	route := hoststate.TunnelConfigRoute{ID: "route_01", Protocol: "http", OriginScheme: "http", OriginAddress: "127.0.0.1:3000", TLSVerification: "not_applicable", DesiredState: "active"}
	running, err := (OriginStreamForwarder{Transport: &OriginHTTPTransport{}, InspectorHTTP: service}).Start(ctx, active, []hoststate.TunnelConfigRoute{route})
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close(context.Background())
	ask := func() io.ReadWriteCloser {
		t.Helper()
		stream, err := edge.OpenStream(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stream.Close() })
		if err := connectorprotocol.WriteStreamOpen(stream, connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: identity.AccountID, TunnelID: identity.TunnelID, ConnectorID: identity.ConnectorID, SessionID: identity.SessionID, ProcessGeneration: 1, Generation: 1, RouteID: route.ID, RequestID: "request_inspect", Kind: connectorprotocol.InspectorHTTP}); err != nil {
			t.Fatal(err)
		}
		request, _ := http.NewRequest(http.MethodGet, "http://paperboatd.local/v1/inspector/records", nil)
		_ = request.Write(stream) // the one over the bound may be closed before it is written
		return stream
	}
	for range maximumInspectorStreams {
		ask()
		select {
		case <-service.started:
		case <-ctx.Done():
			t.Fatal("an inspector request within the bound was not answered")
		}
	}
	over := ask()
	closed := make(chan struct{})
	go func() { _, _ = over.Read(make([]byte, 1)); close(closed) }()
	select {
	case <-closed:
	case <-service.started:
		t.Fatal("a 17th inspector request was answered")
	case <-time.After(5 * time.Second):
		t.Fatal("a 17th inspector request was left open")
	}
}

type nilStream struct{}

func (nilStream) Read([]byte) (int, error)    { return 0, io.EOF }
func (nilStream) Write(p []byte) (int, error) { return len(p), nil }
func (nilStream) Close() error                { return nil }
