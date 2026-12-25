package runtimeattachment

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/connector"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// Prod canary 12-05..12-11 (websocket close 1006): on every worker replacement (process_generation 1->2) the
// retiring worker's Shutdown closed its carriers (pool_shutdown) under an open temporary tunnel websocket, though the
// next worker's carriers already served. The retiring worker now keeps its carriers until its open streams
// end, and closes the ones still open at the drain limit.
func TestRetiringWorkerKeepsAnOpenLeaseWebsocket(t *testing.T) {
	for _, end := range []string{"websocket ends", "drain limit"} {
		t.Run(end, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if end == "drain limit" {
				previous := terminalDrainLimit
				terminalDrainLimit = handoverQuiet + 2*time.Second
				t.Cleanup(func() { terminalDrainLimit = previous })
			}
			h := startRuntimeCarrier(t, ctx, runtimeCarrierOptions{expiry: time.Now().Add(time.Hour), status: func() int { return http.StatusOK }, listen: startEchoWebsocketOrigin(t)})
			var edge *connector.DataCarrier
			select {
			case dial := <-h.edges:
				edge = dial.edge
			case <-ctx.Done():
				t.Fatal("runtime carrier was not admitted")
			}
			service := h.service
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
				if hubs, _ := service.Hubs(); len(hubs) != 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("runtime carrier never came into service")
				}
			}
			service.attached = func() int { return 0 }
			socket, reader := openCarrierWebsocket(t, ctx, edge)
			if err := echoWithin(socket, reader, "before"); err != nil {
				t.Fatal(err)
			}
			// What the worker does on its quit: drain, then Shutdown.
			started := time.Now()
			drained, closed := make(chan error, 1), make(chan error, 1)
			go func() {
				drained <- service.DrainBrowserTerminals(ctx)
				closed <- service.Shutdown(ctx)
			}()
			for {
				stream, open, err := edge.AcceptStream(ctx)
				if err != nil {
					t.Fatalf("no goaway: %v", err)
				}
				_ = stream.Close()
				if open.Kind == connectorprotocol.Goaway {
					break
				}
			}
			// Past the handover (the edge sends new requests to the next worker) the websocket still works.
			time.Sleep(handoverQuiet + time.Second)
			if err := echoWithin(socket, reader, "after-handover"); err != nil {
				t.Fatalf("the retiring worker cut an open temporary tunnel websocket: %v", err)
			}
			select {
			case <-drained:
				t.Fatal("the drain ended while a temporary tunnel websocket was open")
			default:
			}
			if end == "websocket ends" {
				_ = socket.Close()
				select {
				case err := <-drained:
					if err != nil {
						t.Fatal(err)
					}
				case <-time.After(3 * time.Second):
					t.Fatal("the drain did not end when the websocket closed")
				}
			} else {
				select {
				case err := <-drained:
					if err != nil || time.Since(started) < terminalDrainLimit-100*time.Millisecond {
						t.Fatalf("drain ended after %v (%v), want the limit %v", time.Since(started), err, terminalDrainLimit)
					}
				case <-time.After(terminalDrainLimit + 3*time.Second):
					t.Fatal("the drain outlived its limit")
				}
			}
			select {
			case err := <-closed:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(handoverQuiet + 3*time.Second):
				t.Fatal("Shutdown did not finish after the drain")
			}
			if end == "drain limit" {
				// The websocket that outlived the limit is closed with its carrier, not left hanging.
				if err := echoWithin(socket, reader, "after-limit"); err == nil {
					t.Fatal("an open stream outlived the retiring worker's drain limit")
				}
			}
		})
	}
}

// startEchoWebsocketOrigin answers every upgrade with 101 and then echoes the connection's bytes.
func startEchoWebsocketOrigin(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer connection.Close()
				reader := bufio.NewReader(connection)
				if _, err := http.ReadRequest(reader); err != nil {
					return
				}
				if _, err := io.WriteString(connection, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"); err != nil {
					return
				}
				_, _ = io.Copy(connection, reader)
			}()
		}
	}()
	return listener.Addr().String()
}

// openCarrierWebsocket opens a websocket on the runtime route over the edge end of the carrier, as an edge does for a browser.
func openCarrierWebsocket(t *testing.T, ctx context.Context, edge *connector.DataCarrier) (io.ReadWriteCloser, *bufio.Reader) {
	t.Helper()
	stream, err := edge.OpenStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stream.Close() })
	open := connector.StreamOpen{Protocol: connectorprotocol.ProtocolName, Version: connectorprotocol.ProtocolVersion, AccountID: "account-test", TunnelID: "machine-test", ConnectorID: "machine-test", SessionID: "session-test", ProcessGeneration: 1, Generation: 1, RouteID: "route-test", RequestID: "request-websocket", Kind: "http"}
	if err := connectorprotocol.WriteStreamOpen(stream, open); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stream, "GET /socket HTTP/1.1\r\nHost: runtime.example.test\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(stream)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("upgrade answered %d", response.StatusCode)
	}
	return stream, reader
}

// echoWithin sends payload over the websocket and waits up to 3 s for the origin's echo.
func echoWithin(socket io.Writer, reader *bufio.Reader, payload string) error {
	result := make(chan error, 1)
	go func() {
		if _, err := io.WriteString(socket, payload); err != nil {
			result <- err
			return
		}
		got := make([]byte, len(payload))
		if _, err := io.ReadFull(reader, got); err != nil {
			result <- err
			return
		}
		if string(got) != payload {
			result <- errors.New("echo returned " + string(got))
			return
		}
		result <- nil
	}()
	select {
	case err := <-result:
		return err
	case <-time.After(3 * time.Second):
		return errors.New("no echo within 3 s")
	}
}
