//go:build darwin || linux || windows

package runtime

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/server"
	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/streamauth"
)

var errCovR2HostdTerminalsDrained = errors.New("covr2hostd terminal drain sentinel")

// covR2HostdBlockingTerminals is a DrainBrowserTerminals fake that blocks
// until released (or, with waitCtx, until the drain context ends) and reports
// whether DrainLocal started it.
type covR2HostdBlockingTerminals struct {
	entered     chan struct{}
	release     chan struct{}
	err         error
	waitCtx     bool
	enteredOnce sync.Once
	releaseOnce sync.Once
}

func newCovR2HostdBlockingTerminals(drainErr error, waitCtx bool) *covR2HostdBlockingTerminals {
	return &covR2HostdBlockingTerminals{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		err:     drainErr,
		waitCtx: waitCtx,
	}
}

func (f *covR2HostdBlockingTerminals) DrainBrowserTerminals(ctx context.Context) error {
	f.enteredOnce.Do(func() { close(f.entered) })
	if f.waitCtx {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-f.release:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (f *covR2HostdBlockingTerminals) covR2HostdRelease() {
	f.releaseOnce.Do(func() { close(f.release) })
}

// covR2HostdDrainHost builds a Host whose HTTP service was never started, so
// HTTPService.Shutdown returns nil at once and a DrainLocal result is made
// only by the drains under test.
func covR2HostdDrainHost(t *testing.T, terminals *covR2HostdBlockingTerminals, dispatch *server.NativeDispatchHandler) *Host {
	t.Helper()
	httpService, err := NewHTTPService(HTTPConfig{Address: "127.0.0.1:0", Handler: http.NotFoundHandler()})
	if err != nil {
		t.Fatal(err)
	}
	return &Host{http: httpService, terminals: terminals, nativeDispatch: dispatch}
}

func covR2HostdIdleDispatch(t *testing.T) *server.NativeDispatchHandler {
	t.Helper()
	never := make(chan struct{})
	dispatch, err := server.NewNativeDispatchHandler(server.NativeDispatchConfig{
		Token:             strings.Repeat("a", 43),
		MaximumConcurrent: 8,
		HandshakeTimeout:  time.Second,
		Fence:             func(context.Context) (func(), <-chan struct{}, error) { return func() {}, never, nil },
		Authorize:         func(context.Context, streamauth.Header) (string, error) { return "access", nil },
		ServeStream:       func(context.Context, streamauth.Header, net.Conn) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dispatch.Close(context.Background()) })
	return dispatch
}

// DrainLocal must wait for the browser-terminal drain and join its error
// instead of returning as soon as the (here idle) HTTP and transfer drains
// finish. A nil nativeDispatch takes the no-transfers branch.
func TestCovR2HostdDrainLocalWaitsForTerminalsAndJoinsTheirError(t *testing.T) {
	terminals := newCovR2HostdBlockingTerminals(errCovR2HostdTerminalsDrained, false)
	t.Cleanup(terminals.covR2HostdRelease)
	host := covR2HostdDrainHost(t, terminals, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- host.DrainLocal(ctx) }()
	select {
	case <-terminals.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("DrainLocal never started the browser-terminal drain")
	}
	select {
	case err := <-drained:
		t.Fatalf("DrainLocal returned %v while the terminal drain was still blocked", err)
	case <-time.After(50 * time.Millisecond):
	}
	terminals.covR2HostdRelease()
	select {
	case err := <-drained:
		if !errors.Is(err, errCovR2HostdTerminalsDrained) {
			t.Fatalf("DrainLocal error=%v, want the joined terminal drain error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DrainLocal did not return after the terminal drain completed")
	}
}

// DrainLocal passes its own context to the terminal drain: cancelling it ends
// the drain and the context error is joined into the result, with an idle
// (non-nil) native dispatch contributing no error and no hang.
func TestCovR2HostdDrainLocalPropagatesContextCancellationToTerminalDrain(t *testing.T) {
	terminals := newCovR2HostdBlockingTerminals(nil, true)
	host := covR2HostdDrainHost(t, terminals, covR2HostdIdleDispatch(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- host.DrainLocal(ctx) }()
	select {
	case <-terminals.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("DrainLocal never started the browser-terminal drain")
	}
	cancel()
	select {
	case err := <-drained:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("DrainLocal error=%v, want context.Canceled from the terminal drain", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DrainLocal hung after its context was cancelled")
	}
}

// The three drains run concurrently: while an HTTP request is still in
// flight, the terminal drain must already have started and the listener must
// have stopped accepting, yet the in-flight request still completes. Only
// then does DrainLocal return, joining the terminal drain's error.
func TestCovR2HostdDrainLocalStartsDrainingWhileHTTPRequestInFlight(t *testing.T) {
	handlerEntered := make(chan struct{}, 1)
	handlerRelease := make(chan struct{})
	var handlerReleaseOnce sync.Once
	releaseHandler := func() { handlerReleaseOnce.Do(func() { close(handlerRelease) }) }

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case handlerEntered <- struct{}{}:
		default:
		}
		<-handlerRelease
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	})
	httpService, err := NewHTTPService(HTTPConfig{Address: "127.0.0.1:0", Handler: handler})
	if err != nil {
		t.Fatal(err)
	}
	if err := httpService.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutdownCancel()
		_ = httpService.Shutdown(shutdownCtx)
	})
	t.Cleanup(releaseHandler)
	address := httpService.Address().String()

	terminals := newCovR2HostdBlockingTerminals(errCovR2HostdTerminalsDrained, false)
	t.Cleanup(terminals.covR2HostdRelease)

	type covR2HostdHTTPResult struct {
		status int
		body   string
		err    error
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	responseCh := make(chan covR2HostdHTTPResult, 1)
	go func() {
		response, err := client.Get("http://" + address + "/")
		if err != nil {
			responseCh <- covR2HostdHTTPResult{err: err}
			return
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		responseCh <- covR2HostdHTTPResult{status: response.StatusCode, body: string(body), err: err}
	}()
	select {
	case <-handlerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("the HTTP request never reached the handler")
	}

	host := &Host{http: httpService, terminals: terminals}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	drained := make(chan error, 1)
	go func() { drained <- host.DrainLocal(ctx) }()

	// The terminal drain starts while the HTTP shutdown is still waiting for
	// the in-flight request: it was not queued behind that shutdown.
	select {
	case <-terminals.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the terminal drain did not start while the HTTP request was in flight")
	}
	select {
	case err := <-drained:
		t.Fatalf("DrainLocal returned %v while the request and terminal drain were still blocked", err)
	case <-time.After(50 * time.Millisecond):
	}
	// New connections are refused while the in-flight one is drained.
	deadline := time.Now().Add(2 * time.Second)
	for {
		connection, dialErr := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if dialErr != nil {
			break
		}
		_ = connection.Close()
		if time.Now().After(deadline) {
			t.Fatal("new connections were still accepted while DrainLocal drained the in-flight request")
		}
		time.Sleep(5 * time.Millisecond)
	}

	releaseHandler()
	select {
	case result := <-responseCh:
		if result.err != nil || result.status != http.StatusOK || result.body != "ok" {
			t.Fatalf("in-flight request status=%d body=%q err=%v, want 200 ok (drain must not cut it)", result.status, result.body, result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the in-flight request did not complete during the drain")
	}

	terminals.covR2HostdRelease()
	select {
	case err := <-drained:
		if !errors.Is(err, errCovR2HostdTerminalsDrained) {
			t.Fatalf("DrainLocal error=%v, want the joined terminal drain error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("DrainLocal did not return after every drain completed")
	}
}
