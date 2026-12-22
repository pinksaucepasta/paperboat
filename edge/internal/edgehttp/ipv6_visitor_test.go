package edgehttp

import (
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// Both kinds of visitor arrive on one [::] socket: the IP rules, the limits and the forwarded headers must see
// 127.0.0.1 and ::1, never ::ffff:127.0.0.1.

func TestVisitorAddressOnADualStackListener(t *testing.T) {
	var asked, forwarded string
	policy, err := New(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 1024,
		Readiness:      readinessFunc(func(string) (string, string, bool) { return "ready", "", true }),
		AddressAllowed: func(_, address string) bool { asked = address; return true },
	}, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { forwarded = r.Header.Get("X-Forwarded-For") }))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "[::]:0")
	if err != nil {
		t.Skipf("no IPv6 on this machine: %v", err)
	}
	server := httptest.NewUnstartedServer(policy)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	defer server.Close()
	_, port, _ := net.SplitHostPort(listener.Addr().String())
	for _, address := range []string{"127.0.0.1", "::1"} {
		asked, forwarded = "", ""
		request, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+net.JoinHostPort(address, port), nil)
		request.Host = "app.preview.example.test"
		response, err := server.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if asked != address || forwarded != address {
			t.Errorf("visitor %s: the rules saw %q, the app %q", address, asked, forwarded)
		}
	}
}

func TestPublicUDPServesBothFamiliesOnOnePort(t *testing.T) {
	seen := make(chan string, 64)
	n := newTCPNode(t, true, func(_, address string) bool { seen <- address; return true })
	n.p.cfg.ListenHost = "::"
	port := freePublicPort(t)
	udpHolder(t, n, port, echoAnswer)
	if err := n.p.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"127.0.0.1", "::1"} {
		c, err := net.Dial("udp", net.JoinHostPort(address, strconv.Itoa(int(port))))
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		waitFor(t, "an answer over "+address, func() bool { return ask(t, c.(*net.UDPConn), []byte("hello"), 200*time.Millisecond) != nil })
		if got := <-seen; got != address {
			t.Errorf("the rules saw %q for a client at %s", got, address)
		}
		for len(seen) > 0 {
			<-seen
		}
	}
}
