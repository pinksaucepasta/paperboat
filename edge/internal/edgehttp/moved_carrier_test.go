package edgehttp

import (
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/nodemesh"
)

// A new visitor of a name whose machine moved goes to the edge it is on now; with no such edge yet, or none that takes
// the visitor, this one still serves it. A name that did not move is served here whoever else holds it.
func TestSharedTLSNewVisitorOfMovedNameGoesToItsNewEdge(t *testing.T) {
	match, _ := browserTestMatch()
	clientTLS, serverTLS, _, _, _ := task24Certificates(t, match.Host)
	clientTLS.ServerName = match.Host
	for name, test := range map[string]struct {
		moved, held, fails bool
		forwarded          int64
	}{
		"moved":                 {moved: true, held: true, forwarded: 1},
		"moved, nowhere yet":    {moved: true},
		"moved, new edge fails": {moved: true, held: true, fails: true},
		"not moved":             {held: true},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			registry, _ := NewDataCarrierRouteRegistry(DataCarrierRouteRegistryConfig{})
			defer registry.Close()
			held := func(string) bool { return true } // the name's carrier is attached here
			shared := newSharedTLSListener(raw, &takedownAuthority{}, registry, held, "", held, nil, nil)
			shared.moved = func(string) bool { return test.moved }
			dir := &startingDir{seed: make(chan struct{})}
			close(dir.seed)
			dir.holds.Store(test.held)
			var forwarder Forwarder = dir
			if test.fails {
				forwarder = failingHolder{}
			}
			shared.SetForwarding(ForwardHooks{Forwarder: forwarder})
			server := &http.Server{TLSConfig: serverTLS, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "here") })}
			defer server.Close()
			go server.ServeTLS(shared, "", "")
			client := &http.Client{Timeout: exchangeBudget, Transport: &http.Transport{TLSClientConfig: clientTLS, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", raw.Addr().String())
			}}}
			response, err := client.Get("https://" + match.Host + "/")
			if err == nil {
				defer response.Body.Close()
			}
			if got := dir.forwarded.Load(); got != test.forwarded {
				t.Fatalf("forwarded %d times, want %d", got, test.forwarded)
			}
			if test.forwarded != 0 { // the fake holder closes the connection
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if body, _ := io.ReadAll(response.Body); string(body) != "here" {
				t.Fatalf("answered %d %q, want this edge's answer", response.StatusCode, body)
			}
		})
	}
}

// A raw TCP visitor of a moved machine's port is passed on too, and the port is no longer announced from here.
func TestPublicTCPNewVisitorOfMovedMachineGoesToItsNewEdge(t *testing.T) {
	var port uint16
	var connector *testCarrierClient
	retryOnPortInUse(t, 1, func(ports []uint16) error {
		port = ports[0]
		holder := newTCPNode(t, false, nil)
		connector, _ = tcpHolder(t, holder, port)
		old := newTCPNode(t, true, nil)
		_, decision := tcpHolder(t, old, port)
		if held := old.routes.HeldFromDecisions([]connectorprotocol.IngressDecision{decision}); len(held) != 1 {
			t.Fatalf("held before the move: %v", held)
		}
		old.routes.decisionCarrier(decision).SetMoved(true)
		if held := old.routes.HeldFromDecisions([]connectorprotocol.IngressDecision{decision}); len(held) != 0 {
			t.Fatalf("held after the move: %v", held)
		}
		old.p.SetForwarding(ForwardHooks{Forwarder: &directory{t: t, holders: map[string][]*tcpNode{nodemesh.TCPKey(port): {holder}}}})
		return old.reconcileOrClose(t.Context())
	})
	visitor, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer visitor.Close()
	if _, err := visitor.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	stream, _ := readStreamOpen(t, connector)
	got := make([]byte, 5)
	if _, err := io.ReadFull(stream, got); err != nil || string(got) != "hello" {
		t.Fatalf("bytes at the new edge's carrier: %q %v", got, err)
	}
}
