package runtime

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
	"github.com/pinksaucepasta/paperboat/edge/internal/edgehttp"
)

// a test VM feat9: at pb update the old worker's tunnel carrier closed while the edge still routed
// the temporary tunnel to it, and 21 temporary tunnel GETs failed. The handover is make-before-break: the old
// worker sends a goaway and keeps serving, the server names the new worker's carrier, the edge
// keeps the old one serving until the new one attaches, then the old one closes. A GET every
// 50 ms through all of it never fails.
func TestEndpointRouteMovesToTheNextWorkerWithoutAFailedRequest(t *testing.T) {
	oldRuntime := runtimeAdmission(t)
	oldEndpoint := endpointAdmission(oldRuntime, "public")
	newRuntime := oldRuntime
	newRuntime.Binding.SessionID, newRuntime.Binding.ProcessGeneration, newRuntime.AttachmentGeneration = "session_2", 2, 2
	newEndpoint := endpointAdmission(newRuntime, "public")
	newEndpoint.AttachmentGeneration = oldEndpoint.AttachmentGeneration + 1
	epoch, node := oldRuntime.Binding.EdgeProcessEpoch, oldRuntime.Binding.EdgeNodeID

	source := &runtimeSourceFake{admissions: []runtimewire.Admission{oldRuntime, oldEndpoint}}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: node, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewDataCarrierLeaseRegistry(edgehttp.DataCarrierLeaseRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	endpoints := endpointRegistry(t, epoch)
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Endpoints: endpoints, Interval: 20 * time.Millisecond, EndpointInterval: 20 * time.Millisecond, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return len(expected.Snapshot()) == 2 })

	identity := func(a runtimewire.Admission) datacarrier.Identity {
		ea, err := control.ExpectedRuntimeAdmissionOnNode(a, node, epoch, "", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return ea.Identity
	}
	oldServer, oldClient := handoverCarrier(t, identity(oldEndpoint), expected, "old")
	handleInBackground(t, ctx, w, oldServer)
	host := oldEndpoint.Hostname
	waitRuntime(t, func() bool { r, ok := endpoints.Lookup(host); return ok && r.Server == oldServer })

	transport, err := edgehttp.NewDataCarrierLeaseTransport(edgehttp.DataCarrierLeaseTransportConfig{Registry: endpoints, StreamOpenTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var failures []string
	served := map[string]int{}
	stop := make(chan struct{})
	probing := make(chan struct{})
	go func() {
		defer close(probing)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			request := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
			request.Host = host
			response, err := transport.RoundTrip(request)
			var body []byte
			if err == nil {
				body, err = io.ReadAll(response.Body)
				_ = response.Body.Close()
			}
			mu.Lock()
			if err != nil || response.StatusCode != http.StatusOK {
				failures = append(failures, time.Now().Format("15:04:05.000")+" "+errText(err))
			} else {
				served[string(body)]++
			}
			mu.Unlock()
		}
	}()
	time.Sleep(200 * time.Millisecond)

	// The old worker goes away: goaway first, then the server names the new worker's carrier.
	sendHostGoaway(t, oldClient, identity(oldEndpoint), oldEndpoint.Binding.RouteID)
	waitRuntime(t, oldServer.DrainingNow)
	source.mu.Lock()
	source.admissions = []runtimewire.Admission{newRuntime, newEndpoint}
	source.mu.Unlock()
	time.Sleep(300 * time.Millisecond) // several pulls: the old carrier still serves the route
	if r, ok := endpoints.Lookup(host); !ok || r.Server != oldServer {
		t.Fatal("the route left the old carrier before the new one attached")
	}

	newServer, _ := handoverCarrier(t, identity(newEndpoint), expected, "new")
	handleInBackground(t, ctx, w, newServer)
	waitRuntime(t, func() bool { r, ok := endpoints.Lookup(host); return ok && r.Server == newServer })
	time.Sleep(200 * time.Millisecond)
	_ = oldClient.Close()
	time.Sleep(300 * time.Millisecond)
	close(stop)
	<-probing

	mu.Lock()
	defer mu.Unlock()
	if len(failures) != 0 {
		t.Fatalf("%d requests failed during the handover: %v", len(failures), failures)
	}
	if served["old"] == 0 || served["new"] == 0 {
		t.Fatalf("served %v, want requests on both workers", served)
	}
}

func errText(err error) string {
	if err == nil {
		return "status not 200"
	}
	return err.Error()
}

// handoverCarrier is one worker's carrier to the edge, authorized by the edge's expected
// admissions, whose host answers every request with name.
func handoverCarrier(t *testing.T, identity datacarrier.Identity, expected *datacarrier.ExpectedAdmissionRegistry, name string) (*datacarrier.Server, *testCarrierClient) {
	t.Helper()
	return handoverCarrierServing(t, identity, expected, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, name)
	}))
}

func handoverCarrierServing(t *testing.T, identity datacarrier.Identity, expected *datacarrier.ExpectedAdmissionRegistry, handler http.Handler) (*datacarrier.Server, *testCarrierClient) {
	t.Helper()
	local, remote := net.Pipe()
	config := datacarrier.DefaultConfig()
	config.Identity = identity
	config.Authorize = expected
	server, err := datacarrier.NewServer(context.Background(), remote, config)
	if err != nil {
		t.Fatal(err)
	}
	client, err := newTestCarrierClient(context.Background(), local, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		for {
			stream, _, err := client.AcceptStream(context.Background())
			if err != nil {
				return
			}
			go func() {
				_ = serveTestHTTPStream(context.Background(), stream, handler, 4096, time.Second)
			}()
		}
	}()
	return server, client
}

func sendHostGoaway(t *testing.T, client *testCarrierClient, id datacarrier.Identity, routeID string) {
	t.Helper()
	stream, err := client.OpenStream(context.Background(), connectorprotocol.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: id.AccountID, TunnelID: id.TunnelID, ConnectorID: id.ConnectorID, SessionID: id.SessionID, ProcessGeneration: id.ProcessGeneration, Generation: id.Generation, RouteID: routeID, RequestID: "request_goaway", Kind: connectorprotocol.Goaway})
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := connectorprotocol.WriteGoawayNotice(stream, connectorprotocol.GoawayHostDraining, time.Now().Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
}

// A machine that moves to another edge region keeps this edge's carrier for what is open on it (12-23: a move cut every
// WebSocket at once). The server says so (Draining): the open WebSocket goes on, the name is announced to no peer, and
// moving back ends that state. A withdrawn route, and one withdrawn without the word, is cut at once.
func TestMovedMachineKeepsOpenWebSocketUntilWithdrawn(t *testing.T) {
	runtimeRoute := runtimeAdmission(t)
	endpoint := endpointAdmission(runtimeRoute, "public")
	epoch, node, host := runtimeRoute.Binding.EdgeProcessEpoch, runtimeRoute.Binding.EdgeNodeID, endpoint.Hostname
	source := &runtimeSourceFake{admissions: []runtimewire.Admission{runtimeRoute, endpoint}}
	expected, err := datacarrier.NewExpectedAdmissionRegistry(datacarrier.ExpectedAdmissionRegistryConfig{NodeID: node, ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	routes, err := edgehttp.NewDataCarrierLeaseRegistry(edgehttp.DataCarrierLeaseRegistryConfig{BaseDomain: "runtime.example.test", ProcessEpoch: epoch})
	if err != nil {
		t.Fatal(err)
	}
	endpoints := endpointRegistry(t, epoch)
	w := &RuntimeCarrierWorker{Source: source, Expected: expected, Routes: routes, Endpoints: endpoints, Interval: 20 * time.Millisecond, EndpointInterval: 20 * time.Millisecond, Timeout: time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Shutdown(context.Background()) }()
	waitRuntime(t, func() bool { return len(expected.Snapshot()) == 2 })
	admitted, err := control.ExpectedRuntimeAdmissionOnNode(endpoint, node, epoch, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	server, _ := handoverCarrierServing(t, admitted.Identity, expected, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		_, _ = io.Copy(conn, buffered)
	}))
	handleInBackground(t, ctx, w, server)
	serves := func() bool { r, ok := endpoints.Lookup(host); return ok && r.Server == server }
	waitRuntime(t, serves)

	transport, err := edgehttp.NewDataCarrierLeaseTransport(edgehttp.DataCarrierLeaseTransportConfig{Registry: endpoints, StreamOpenTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	open := func() io.ReadWriteCloser {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "https://"+host+"/socket", nil)
		request.Host = host
		request.Header.Set("Connection", "Upgrade")
		request.Header.Set("Upgrade", "websocket")
		response, err := transport.RoundTrip(request)
		if err != nil || response.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("open the websocket: %v %v", response, err)
		}
		return response.Body.(io.ReadWriteCloser)
	}
	echoes := func(socket io.ReadWriteCloser) {
		t.Helper()
		got := make([]byte, 4)
		if _, err := socket.Write([]byte("ping")); err != nil {
			t.Fatalf("write to the open websocket: %v", err)
		}
		if _, err := io.ReadFull(socket, got); err != nil || string(got) != "ping" {
			t.Fatalf("echo %q %v", got, err)
		}
	}
	answer := func(draining bool, admissions ...runtimewire.Admission) {
		source.mu.Lock()
		defer source.mu.Unlock()
		source.admissions = nil
		for _, a := range admissions {
			a.Draining = draining
			source.admissions = append(source.admissions, a)
		}
	}
	cutAtOnce := func(socket io.ReadWriteCloser) {
		t.Helper()
		ended := make(chan error, 1)
		go func() { _, err := socket.Read(make([]byte, 1)); ended <- err }()
		select {
		case err := <-ended:
			if err == nil {
				t.Fatal("the withdrawn websocket still carries data")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the withdrawal left the websocket open")
		}
	}

	socket := open()
	defer socket.Close()
	echoes(socket)
	answer(true, runtimeRoute, endpoint)
	waitRuntime(t, server.Moved)
	time.Sleep(100 * time.Millisecond) // several pulls
	echoes(socket)
	if held := append(endpoints.HeldHosts(), routes.HeldHosts()...); len(held) != 0 || !endpoints.Moved(host) {
		t.Fatalf("a moved machine is still announced here: %v", held)
	}
	answer(false, runtimeRoute, endpoint) // it moved back
	waitRuntime(t, func() bool { return !server.Moved() && len(endpoints.HeldHosts()) == 1 })
	echoes(socket)

	answer(true, runtimeRoute, endpoint)
	waitRuntime(t, server.Moved)
	answer(true, runtimeRoute) // the temporary tunnel was deleted or its access revoked during the drain
	cutAtOnce(socket)

	answer(false, runtimeRoute, endpoint)
	waitRuntime(t, serves)
	second := open()
	defer second.Close()
	echoes(second)
	answer(false) // withdrawn, no reason given
	cutAtOnce(second)
}
