package edgehttp

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// upgradeTransport bridges like the carrier transports: the 101 response body is a dataCarrierRouteUpgradeBody
// over the connection to the machine.
type upgradeTransport struct{ machine string }

func (t upgradeTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	conn, err := net.Dial("tcp", t.machine)
	if err != nil {
		return nil, err
	}
	if err := request.Write(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if response.StatusCode == http.StatusSwitchingProtocols {
		response.Body = newUpgradeBody(response, &dataCarrierRouteUpgradeBody{reader: reader, stream: conn})
	}
	return response, nil
}

// At the drain deadline an open WebSocket is closed with 1001 "going away" on both sides, never cut (1006).
func TestDrainClosesOpenWebSocketWithGoingAway(t *testing.T) {
	machineClose := make(chan error, 1)
	machine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			machineClose <- err
			return
		}
		ctx := context.Background()
		for {
			kind, message, err := c.Read(ctx)
			if err != nil {
				machineClose <- err
				return
			}
			if err := c.Write(ctx, kind, message); err != nil {
				machineClose <- err
				return
			}
		}
	}))
	defer machine.Close()
	target, _ := url.Parse(machine.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = upgradeTransport{machine: target.Host}
	edge := httptest.NewServer(proxy)
	defer edge.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	browser, _, err := websocket.Dial(ctx, "ws"+edge.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.CloseNow()
	if err := browser.Write(ctx, websocket.MessageText, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, message, err := browser.Read(ctx); err != nil || string(message) != "hello" {
		t.Fatalf("echo = %q, %v", message, err)
	}

	closing, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if open := CloseUpgradedStreams(closing); open != 0 {
		t.Fatalf("%d upgraded streams still open", open)
	}
	_, _, err = browser.Read(ctx)
	if status := websocket.CloseStatus(err); status != websocket.StatusGoingAway {
		t.Fatalf("browser got %v (status %d), want close 1001", err, status)
	}
	select {
	case err := <-machineClose:
		if status := websocket.CloseStatus(err); status != websocket.StatusGoingAway {
			var closeErr websocket.CloseError
			t.Fatalf("machine got %v (status %d, close error %v), want close 1001", err, status, errors.As(err, &closeErr))
		}
	case <-ctx.Done():
		t.Fatal("the machine side never ended")
	}
}

// A half-sent frame from the browser is completed before the close frame, so the machine never sees a broken frame.
func TestGoingAwayWaitsForTheFrameBoundary(t *testing.T) {
	var f wsFrames
	frame := []byte{0x81, 0x85, 1, 2, 3, 4, 'h', 'e', 'l', 'l', 'o'}
	f.feed(frame[:4], false)
	if f.atBoundary() {
		t.Fatal("mid-header counted as a boundary")
	}
	next := append(append([]byte(nil), frame[4:]...), 0x81, 0x80, 0, 0, 0, 0)
	if upTo := f.feed(next, true); upTo != len(frame)-4 || !f.atBoundary() {
		t.Fatalf("stopped after %d bytes (boundary %v), want %d", upTo, f.atBoundary(), len(frame)-4)
	}
}
