package runtime

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/datacarrier"
)

// syncBuffer is a log sink that carrier goroutines may write while the test reads it.
type syncBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

// openableCarrierSession opens edge-side streams over pipes whose far end discards what it reads.
type openableCarrierSession struct{ *testCarrierSession }

func (s openableCarrierSession) OpenStream(context.Context) (datacarrier.StreamLink, error) {
	local, remote := net.Pipe()
	go func() { _, _ = io.Copy(io.Discard, remote) }()
	return local, nil
}

// An edge drain (SIGTERM, pbh stop) keeps a carrier stream (a temporary tunnel's websocket) open until it ends within the
// deadline; one still open at the deadline is cut with its carrier and the edge logs why and how many.
func TestCarrierDrainWaitsForOpenStreamsAndNamesTheOnesItCuts(t *testing.T) {
	for _, end := range []string{"stream ends", "deadline"} {
		t.Run(end, func(t *testing.T) {
			var lines syncBuffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&lines, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			config := datacarrier.DefaultConfig()
			config.Identity = datacarrier.Identity{AccountID: "account_1", HostID: "host_1", TunnelID: "tunnel_1", ConnectorID: "connector_1", SessionID: "session_1", ProcessGeneration: 1, Generation: 1}
			config.Authorize = datacarrier.AuthorizerFunc(func(context.Context, datacarrier.Identity, datacarrier.StreamOpen) error { return nil })
			server, err := datacarrier.NewServerWithSession(t.Context(), openableCarrierSession{newTestCarrierSession()}, config)
			if err != nil {
				t.Fatal(err)
			}
			handled := make(chan struct{})
			assembly, err := NewCarrierAssembly(CarrierAssemblyConfig{
				Service: newTelemetryCarrierService(server), DrainMinimum: 10 * time.Millisecond,
				Handle: func(ctx context.Context, _ *datacarrier.Server) error { close(handled); <-ctx.Done(); return ctx.Err() },
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := assembly.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = assembly.Shutdown(ctx)
			})
			<-handled
			stream, err := server.OpenControlStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			const grace = 2 * time.Second
			started := time.Now()
			drained := make(chan struct{})
			go func() { assembly.Drain(t.Context(), started.Add(grace)); close(drained) }()
			select {
			case <-drained:
				t.Fatal("the drain ended under an open stream")
			case <-time.After(500 * time.Millisecond):
			}
			if end == "stream ends" {
				_ = stream.Close()
				select {
				case <-drained:
				case <-time.After(time.Second):
					t.Fatal("the drain did not end when the open stream did")
				}
				if strings.Contains(lines.String(), "carrier_drain_deadline") {
					t.Fatalf("a drain that finished in time logged a cut: %s", lines.String())
				}
				return
			}
			select {
			case <-drained:
			case <-time.After(grace + time.Second):
				t.Fatal("the drain outlived its deadline")
			}
			if time.Since(started) < grace-100*time.Millisecond {
				t.Fatalf("the drain ended after %v, before its deadline %v", time.Since(started), grace)
			}
			if got := lines.String(); !strings.Contains(got, `"msg":"carrier_drain_deadline"`) || !strings.Contains(got, `"open_streams":1`) {
				t.Fatalf("the drain cut an open stream without saying so: %s", got)
			}
			// Past the deadline nothing stays owned: the carrier is closed and the stream it held is cut, not leaked.
			shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = assembly.Shutdown(shutdown)
			select {
			case <-server.Done():
			default:
				t.Fatal("the carrier is still open after the drain deadline and shutdown")
			}
			if _, cut, _ := server.End(); cut != 1 || server.ActiveStreams() != 0 {
				t.Fatalf("the carrier ended with %d cut streams and %d still owned, want 1 and 0", cut, server.ActiveStreams())
			}
		})
	}
}
