package localapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type relayFixture struct {
	server  *httptest.Server // Paperboat
	daemon  *httptest.Server
	reached atomic.Int32 // requests that reached Paperboat
	direct  atomic.Int32 // requests the command sent itself
	dials   atomic.Int32 // connections to Paperboat
	command *http.Client
}

func newRelayFixture(t *testing.T, answer http.HandlerFunc) *relayFixture {
	t.Helper()
	f := &relayFixture{}
	f.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.reached.Add(1)
		answer(w, r)
	}))
	f.server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			f.dials.Add(1)
		}
	}
	f.server.Start()
	t.Cleanup(f.server.Close)
	relay, err := NewServerRelay(f.server.URL, &http.Transport{})
	if err != nil {
		t.Fatal(err)
	}
	f.daemon = httptest.NewServer(relay)
	t.Cleanup(f.daemon.Close)
	f.command = f.client(f.daemon.Listener.Addr().String())
	return f
}

// client is a new command's HTTP client, with the daemon at address.
func (f *relayFixture) client(address string) *http.Client {
	return &http.Client{Transport: newServerRelay(relayDirect{f}, func(ctx context.Context) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", address)
	})}
}

type relayDirect struct{ f *relayFixture }

func (d relayDirect) RoundTrip(r *http.Request) (*http.Response, error) {
	d.f.direct.Add(1)
	return new(http.Transport).RoundTrip(r)
}

func (f *relayFixture) post(ctx context.Context, client *http.Client, body string) (int, string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.server.URL+"/v1/things/a%2Fb?x=1", strings.NewReader(body))
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer command-token")
	response, err := client.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	return response.StatusCode, string(answer), err
}

// Every pb command paid a name lookup, a TCP and a TLS handshake before its first request (~0.35 s at 0.18 s away).
func TestCommandsShareTheDaemonsServerConnection(t *testing.T) {
	f := newRelayFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.RequestURI != "/v1/things/a%2Fb?x=1" || r.Header.Get("Authorization") != "Bearer command-token" || r.Header.Get(relayServerHeader) != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Errorf("the server saw %s %v", r.RequestURI, r.Header)
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write(append([]byte("refused "), body...))
	})
	for range 3 {
		status, answer, err := f.post(t.Context(), f.client(f.daemon.Listener.Addr().String()), "one")
		if err != nil || status != http.StatusConflict || answer != "refused one" {
			t.Fatalf("status=%d answer=%q err=%v", status, answer, err)
		}
	}
	if f.dials.Load() != 1 || f.direct.Load() != 0 || f.reached.Load() != 3 {
		t.Fatalf("server connections=%d direct=%d requests=%d, want 1, 0, 3", f.dials.Load(), f.direct.Load(), f.reached.Load())
	}
}

func TestACommandWithoutItsDaemonAsksTheServerItself(t *testing.T) {
	f := newRelayFixture(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	other, err := NewServerRelay("https://other.example.test", http.DefaultTransport)
	if err != nil {
		t.Fatal(err)
	}
	otherDaemon := httptest.NewServer(other)
	defer otherDaemon.Close()
	without := httptest.NewServer(http.NotFoundHandler()) // a daemon that has no relay
	defer without.Close()
	gone := httptest.NewServer(nil)
	gone.Close()
	for name, daemon := range map[string]*httptest.Server{"signed in elsewhere": otherDaemon, "no relay": without, "not running": gone} {
		f.reached.Store(0)
		f.direct.Store(0)
		status, answer, err := f.post(t.Context(), f.client(daemon.Listener.Addr().String()), "one")
		if err != nil || status != http.StatusOK || answer != "ok" || f.reached.Load() != 1 || f.direct.Load() != 1 {
			t.Errorf("%s: status=%d answer=%q err=%v reached=%d direct=%d", name, status, answer, err, f.reached.Load(), f.direct.Load())
		}
	}
}

// A change the server may have made is not sent again, and the caller learns its answer was lost.
func TestARelayedChangeIsNeverSentTwice(t *testing.T) {
	f := newRelayFixture(t, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	var wrote atomic.Bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) }})
	if _, _, err := f.post(ctx, f.command, "one"); !errors.Is(err, errRelayLost) || f.reached.Load() != 1 || f.direct.Load() != 0 || !wrote.Load() {
		t.Fatalf("err=%v reached=%d direct=%d wrote=%t", err, f.reached.Load(), f.direct.Load(), wrote.Load())
	}
}

// With Paperboat unreachable the command's own attempt gives its error, and it is not reported as a lost answer.
func TestAnUnreachableServerIsReportedByTheCommandItself(t *testing.T) {
	f := newRelayFixture(t, nil)
	f.server.Close()
	var wrote atomic.Bool
	ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{WroteRequest: func(httptrace.WroteRequestInfo) { wrote.Store(true) }})
	if _, _, err := f.post(ctx, f.command, "one"); err == nil || errors.Is(err, errRelayLost) || f.direct.Load() != 1 || wrote.Load() {
		t.Fatalf("err=%v direct=%d wrote=%t", err, f.direct.Load(), wrote.Load())
	}
}

// Releases and receipts held the prompt for a round trip each. The daemon answers them at once and sends them itself,
// again when the server failed.
func TestARequestAfterTheCommandDoesNotHoldIt(t *testing.T) {
	answer, bodies := make(chan int), make(chan string, 4)
	f := newRelayFixture(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- r.RequestURI + " " + r.Header.Get("Authorization") + " " + string(body)
		w.WriteHeader(<-answer)
	})
	status, body, err := f.post(AfterCommand(t.Context()), f.command, "receipt")
	if err != nil || status != http.StatusAccepted || !bytes.Contains([]byte(body), []byte(`"data"`)) {
		t.Fatalf("status=%d body=%q err=%v before the server answered", status, body, err)
	}
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusNoContent} {
		select {
		case got := <-bodies:
			if got != "/v1/things/a%2Fb?x=1 Bearer command-token receipt" {
				t.Fatalf("the server got %q", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the daemon did not send the request")
		}
		answer <- status
	}
	if f.direct.Load() != 0 {
		t.Fatal("the command sent the request itself too")
	}
}
