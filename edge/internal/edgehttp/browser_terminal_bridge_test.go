package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/shared/terminalend"
)

func TestBrowserTerminalBridgeFailureAndRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hub := NewBrowserTerminalHub()
	defer hub.Close()
	identity := testEdgeLeaseIdentity(1, 1)
	fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
	if err := hub.ActivateRoute("route_bridge", fence); err != nil {
		t.Fatal(err)
	}
	key := BrowserTerminalSessionKey{RouteID: "route_bridge", TerminalSessionID: "term_bridge", ProcessGeneration: identity.ProcessGeneration}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			kind, message, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			if err := conn.Write(r.Context(), kind, message); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	completed := make(chan error, 2)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := hub.Subscribe(key, fence, r.URL.Query().Get("attachment"))
		if err != nil {
			completed <- err
			return
		}
		defer sub.Close()
		host, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			completed <- err
			return
		}
		browser, err := websocket.Accept(w, r, nil)
		if err != nil {
			host.CloseNow()
			completed <- err
			return
		}
		completed <- bridgeBrowserTerminal(r.Context(), browser, host, sub, nil, nil, terminalPacing{})
	}))
	defer edge.Close()
	dial := func(id string) *websocket.Conn {
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http")+"?attachment="+id, nil)
		if err != nil {
			t.Fatal(err)
		}
		return conn
	}
	bad := dial("browser_bad")
	if err := bad.Write(ctx, websocket.MessageText, []byte("PRIVATE-terminal-data")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-completed:
		if !errors.Is(err, ErrBrowserTerminalMessage) {
			t.Fatalf("lost protocol cause: %T", err)
		}
	case <-ctx.Done():
		t.Fatal("bridge workers did not finish")
	}
	bad.CloseNow()
	good := dial("browser_good")
	if err := good.Write(ctx, websocket.MessageBinary, []byte{browserTerminalTLSDiscriminator, 1, 2}); err != nil {
		t.Fatal(err)
	}
	kind, message, err := good.Read(ctx)
	if err != nil || kind != websocket.MessageBinary || string(message) != string([]byte{browserTerminalTLSDiscriminator, 1, 2}) {
		t.Fatal("bridge did not recover")
	}
	good.Close(websocket.StatusNormalClosure, "")
	select {
	case err := <-completed:
		if !browserTerminalExpected(err) {
			t.Fatalf("normal close became failure: %T", err)
		}
	case <-ctx.Done():
		t.Fatal("normal close workers did not finish")
	}
}

// A held browser whose carrier ends (a pb update's retiring generation stopping) has its request canceled; the
// bridge still tells it "moved" so it reattaches at once. Canceling the reads first hard-closed the WebSocket and
// the typed close was lost whenever the cancel won against the hub ending the session (terminal-drain, ~40% of runs).
func TestBrowserTerminalBridgeSendsMovedWhenTheRequestIsCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hub := NewBrowserTerminalHub()
	defer hub.Close()
	identity := testEdgeLeaseIdentity(1, 1)
	fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
	if err := hub.ActivateRoute("route_moved", fence); err != nil {
		t.Fatal(err)
	}
	key := BrowserTerminalSessionKey{RouteID: "route_moved", TerminalSessionID: "term_moved", ProcessGeneration: identity.ProcessGeneration}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			kind, message, err := conn.Read(r.Context())
			if err != nil || conn.Write(r.Context(), kind, message) != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	canceled := make(chan context.CancelFunc, 1)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := hub.Subscribe(key, fence, "browser_moved")
		if err != nil {
			return
		}
		defer sub.Close()
		host, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			return
		}
		browser, err := websocket.Accept(w, r, nil)
		if err != nil {
			host.CloseNow()
			return
		}
		requestCtx, cancelRequest := context.WithCancel(r.Context())
		canceled <- cancelRequest
		_ = bridgeBrowserTerminal(requestCtx, browser, host, sub, nil, func(error) (terminalend.Reason, bool) { return terminalend.Moved, true }, terminalPacing{})
	}))
	defer edge.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	echo := []byte{browserTerminalTLSDiscriminator, 1}
	if err := conn.Write(ctx, websocket.MessageBinary, echo); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); err != nil { // the bridge is running both directions
		t.Fatal(err)
	}
	(<-canceled)()
	_, _, err = conn.Read(ctx)
	var closed websocket.CloseError
	if !errors.As(err, &closed) || int(closed.Code) != terminalend.CodeMoved || closed.Reason != string(terminalend.Moved) {
		t.Fatalf("browser saw %v, want close %d %q", err, terminalend.CodeMoved, terminalend.Moved)
	}
}

func TestBrowserTerminalExpectedRequiresEveryLeaf(t *testing.T) {
	if !browserTerminalExpected(errors.Join(context.Canceled, websocket.CloseError{Code: websocket.StatusNormalClosure})) {
		t.Fatal("normal departure")
	}
	for _, err := range []error{errors.Join(context.Canceled, syscall.EIO), errors.Join(websocket.CloseError{Code: websocket.StatusNormalClosure}, context.DeadlineExceeded)} {
		if browserTerminalExpected(err) {
			t.Fatal("operational cause hidden")
		}
	}
}

// The workspace's allowance cut names the plan limit to the browser, and the control plane's own end reason reaches it
// too, with the close code of its reason; any other end is a plain drop (the console reconnects).
func TestBrowserTerminalEndsWithTheTypedReason(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ended := func(reason terminalend.Reason) control.BrowserTerminalAdmission {
		return control.BrowserTerminalAdmission{EndReason: func() terminalend.Reason { return reason }}
	}
	for name, tc := range map[string]struct {
		cause     error
		admission control.BrowserTerminalAdmission
		code      int
		reason    string
	}{
		"revoked":            {context.Canceled, ended(terminalend.Revoked), 4401, "revoked"},
		"terminal ended":     {context.Canceled, ended(terminalend.Ended), 4409, "ended"},
		"control plane down": {context.Canceled, ended(terminalend.EdgeUnavailable), 4504, "edge_unavailable"},
		"plain failure":      {syscall.EIO, ended(""), 1006, ""},
	} {
		t.Run(name, func(t *testing.T) {
			edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				browser, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				defer browser.CloseNow()
				if reason, typed := browserTerminalEnd(tc.cause, tc.admission); typed {
					closeBrowserTerminal(browser, reason)
				}
			}))
			defer edge.Close()
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			_, _, err = conn.Read(ctx)
			var closed websocket.CloseError
			if tc.reason == "" {
				if errors.As(err, &closed) && closed.Reason != "" {
					t.Fatalf("a plain failure was named: %v", err)
				}
				return
			}
			if !errors.As(err, &closed) || int(closed.Code) != tc.code || closed.Reason != tc.reason {
				t.Fatalf("browser saw %v, want %d %q", err, tc.code, tc.reason)
			}
		})
	}
	if !browserTerminalExpected(&control.BrowserTerminalRefused{Reason: terminalend.NoAccess}) || browserTerminalExpected(&control.BrowserTerminalRefused{Reason: terminalend.MachineUnavailable}) {
		t.Fatal("a user-level refusal is expected; an unavailable machine is an edge failure")
	}
}

// A frozen page stops reading while the host keeps sending (output, heartbeats). The edge must hold the host back,
// not end the bridge because its small queue toward the browser is full: that was a reconnect on every resume.
func TestBrowserTerminalBridgeWaitsForAFrozenBrowser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hub := NewBrowserTerminalHub()
	defer hub.Close()
	identity := testEdgeLeaseIdentity(1, 1)
	fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
	if err := hub.ActivateRoute("route_frozen", fence); err != nil {
		t.Fatal(err)
	}
	key := BrowserTerminalSessionKey{RouteID: "route_frozen", TerminalSessionID: "term_frozen", ProcessGeneration: identity.ProcessGeneration}
	const records = 200
	record := make([]byte, 64<<10)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for range records {
			if err := conn.Write(r.Context(), websocket.MessageBinary, record); err != nil {
				return
			}
		}
		_, _, _ = conn.Read(r.Context())
	}))
	defer upstream.Close()
	completed := make(chan error, 1)
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := hub.Subscribe(key, fence, "browser_frozen")
		if err != nil {
			completed <- err
			return
		}
		defer sub.Close()
		host, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			completed <- err
			return
		}
		host.SetReadLimit(browserTerminalMaxRecordBytes)
		browser, err := websocket.Accept(w, r, nil)
		if err != nil {
			host.CloseNow()
			completed <- err
			return
		}
		completed <- bridgeBrowserTerminal(r.Context(), browser, host, sub, nil, nil, terminalPacing{})
	}))
	defer edge.Close()
	browser, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.CloseNow()
	browser.SetReadLimit(browserTerminalMaxRecordBytes + 1)
	time.Sleep(time.Second) // frozen
	for received := 0; received < records; received++ {
		if _, _, err := browser.Read(ctx); err != nil {
			select {
			case cause := <-completed:
				t.Fatalf("bridge ended after %d of %d records: %v", received, records, cause)
			default:
				t.Fatalf("read %d: %v", received, err)
			}
		}
	}
}

// A flood of shared output faster than the browser reads drops that browser's backlog: the bridge stays up, tells
// the browser once with the lagged byte, and keeps delivering live output after it.
func TestBrowserTerminalBridgeTellsALaggingBrowserAndStaysUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	hub := NewBrowserTerminalHub()
	defer hub.Close()
	identity := testEdgeLeaseIdentity(1, 1)
	fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
	if err := hub.ActivateRoute("route_lag", fence); err != nil {
		t.Fatal(err)
	}
	key := BrowserTerminalSessionKey{RouteID: "route_lag", TerminalSessionID: "term_lag", ProcessGeneration: identity.ProcessGeneration}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		_, _, _ = conn.Read(r.Context())
	}))
	defer upstream.Close()
	completed := make(chan error, 1)
	subscribed := make(chan struct{})
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := hub.Subscribe(key, fence, "browser_lag")
		if err != nil {
			completed <- err
			return
		}
		defer sub.Close()
		host, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			completed <- err
			return
		}
		browser, err := websocket.Accept(w, r, nil)
		if err != nil {
			host.CloseNow()
			completed <- err
			return
		}
		close(subscribed)
		completed <- bridgeBrowserTerminal(r.Context(), browser, host, sub, nil, nil, terminalPacing{})
	}))
	defer edge.Close()
	browser, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.CloseNow()
	browser.SetReadLimit(browserTerminalMaxRecordBytes + 1)
	<-subscribed
	publisher, err := hub.RegisterPublisher(key, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer publisher.Close()
	record := make([]byte, 64<<10)
	for range 400 { // 25 MiB while the browser does not read
		if err := publisher.Publish(record); err != nil {
			t.Fatal(err)
		}
	}
	lagged := false
	for !lagged {
		_, message, err := browser.Read(ctx)
		if err != nil {
			t.Fatalf("bridge ended under the flood: %v", err)
		}
		lagged = len(message) == 1 && message[0] == browserTerminalLaggedDiscriminator
	}
	if err := publisher.Publish([]byte("live after lag")); err != nil {
		t.Fatal(err)
	}
	for {
		_, message, err := browser.Read(ctx)
		if err != nil {
			t.Fatalf("no live output after the lag: %v", err)
		}
		if len(message) == 1 && message[0] == browserTerminalLaggedDiscriminator { // the backlog overflowed again, and the live record with it
			if err := publisher.Publish([]byte("live after lag")); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if string(message[1:]) == "live after lag" {
			break
		}
	}
	select {
	case err := <-completed:
		t.Fatalf("bridge ended: %v", err)
	default:
	}
}

// A request canceled from outside ends its connections with closed-connection errors before the bridge cancels its own
// worker context; those are the cancel, not an edge failure (the check looked only at the worker context).
func TestBridgeEndCanceledSeesAnExternalCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	worker, cancelWorker := context.WithCancel(context.WithoutCancel(parent))
	defer cancelWorker()
	closedConn := bridgeEnd{"host_read", fmt.Errorf("failed to read: %w", net.ErrClosed)}
	if bridgeEndCanceled(parent, worker, closedConn) {
		t.Fatal("a closed connection with nothing canceled is a failure")
	}
	cancelParent()
	if !bridgeEndCanceled(parent, worker, closedConn) {
		t.Fatal("a closed connection after the request was canceled from outside was counted as a failure")
	}
	if bridgeEndCanceled(parent, worker, bridgeEnd{"host_read", ErrBrowserTerminalMessage}) {
		t.Fatal("a protocol error was hidden by the cancel")
	}
	cancelWorker()
	if !bridgeEndCanceled(context.Background(), worker, closedConn) {
		t.Fatal("the bridge's own cancel no longer hides the closed connections it causes")
	}
}

// The host's last frame (terminal_stream_end, with the exit status) reaches the browser before the typed
// close, even when the control plane ends the admission before that frame has crossed the edge.
func TestBrowserTerminalBridgeDeliversTheHostsLastFrameBeforeTheClose(t *testing.T) {
	t.Run("admission ends", func(t *testing.T) { testLastHostFrame(t, false) })
	t.Run("shared output ends", func(t *testing.T) { testLastHostFrame(t, true) })
}

func testLastHostFrame(t *testing.T, outputEnds bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hub := NewBrowserTerminalHub()
	defer hub.Close()
	identity := testEdgeLeaseIdentity(1, 1)
	fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
	if err := hub.ActivateRoute("route_end", fence); err != nil {
		t.Fatal(err)
	}
	key := BrowserTerminalSessionKey{RouteID: "route_end", TerminalSessionID: "term_end", ProcessGeneration: identity.ProcessGeneration}
	last := []byte("stream-end")
	stop, ending := make(chan struct{}), make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		<-ending
		time.Sleep(200 * time.Millisecond) // the last frame is still crossing when the end comes
		_ = conn.Write(r.Context(), websocket.MessageBinary, last)
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer upstream.Close()
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sub, err := hub.Subscribe(key, fence, "browser_end")
		if err != nil {
			return
		}
		defer sub.Close()
		host, _, err := websocket.Dial(r.Context(), "ws"+strings.TrimPrefix(upstream.URL, "http"), nil)
		if err != nil {
			return
		}
		browser, err := websocket.Accept(w, r, nil)
		if err != nil {
			host.CloseNow()
			return
		}
		close(ending)
		if outputEnds {
			hub.DeactivateRoute("route_end", fence)
		} else {
			close(stop)
		}
		_ = bridgeBrowserTerminal(r.Context(), browser, host, sub, stop, func(error) (terminalend.Reason, bool) { return terminalend.Ended, true }, terminalPacing{})
	}))
	defer edge.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(edge.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	want, _ := browserTerminalTLSMessage(last)
	_, got, err := conn.Read(ctx)
	if err != nil || string(got) != string(want) {
		t.Fatalf("browser got %q, %v; want the host's last frame before the close", got, err)
	}
	_, _, err = conn.Read(ctx)
	var closed websocket.CloseError
	if !errors.As(err, &closed) || closed.Reason != string(terminalend.Ended) {
		t.Fatalf("browser saw %v, want the ended close", err)
	}
}
