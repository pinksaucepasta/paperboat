package peerquic_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/peertransport/peerquic"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/quic-go/quic-go"
)

type routerFailureHandler struct {
	mu      sync.Mutex
	reasons []string
}

func (*routerFailureHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *routerFailureHandler) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "peer QUIC router failed" {
		return nil
	}
	record.Attrs(func(attr slog.Attr) bool {
		if attr.Key == "reason" {
			h.mu.Lock()
			h.reasons = append(h.reasons, attr.Value.String())
			h.mu.Unlock()
		}
		return true
	})
	return nil
}
func (h *routerFailureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *routerFailureHandler) WithGroup(string) slog.Handler      { return h }

func TestStreamRouterLogsOneLineForAFailedSessionAndNoneForACleanEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(t *testing.T, client *peerquic.Session, router *peerquic.StreamRouter)
		want []string
	}{
		{name: "owner closes", end: func(*testing.T, *peerquic.Session, *peerquic.StreamRouter) {}},
		{name: "peer closes", end: func(t *testing.T, client *peerquic.Session, router *peerquic.StreamRouter) {
			_ = client.Connection.CloseWithError(0, "")
			waitRouter(t, router)
		}},
		{name: "peer rejects", want: []string{"peer_closed_with_error"}, end: func(t *testing.T, client *peerquic.Session, router *peerquic.StreamRouter) {
			_ = client.Connection.CloseWithError(quic.ApplicationErrorCode(7), "")
			waitRouter(t, router)
		}},
		{name: "broken health frame", want: []string{"health_protocol"}, end: func(t *testing.T, client *peerquic.Session, router *peerquic.StreamRouter) {
			stream, err := client.Connection.OpenStreamSync(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			malformed := make([]byte, 22)
			copy(malformed, []byte{'P', 'B', 'L', 'P', 99, 1})
			if _, err := stream.Write(malformed); err != nil {
				t.Fatal(err)
			}
			_ = stream.Close()
			waitRouter(t, router)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			client, server, closePair := routerSessionPair(t)
			defer closePair()
			handler := &routerFailureHandler{}
			previous := slog.Default()
			slog.SetDefault(slog.New(handler))
			defer slog.SetDefault(previous)
			peerquic.ResetRouterFailureLimit()
			router, err := peerquic.NewStreamRouter(server, peerquic.DevelopmentStreamRouterConfig())
			if err != nil {
				t.Fatal(err)
			}
			c.end(t, client, router)
			_ = router.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			if err := diagnosticlog.Flush(ctx); err != nil {
				t.Fatal(err)
			}
			handler.mu.Lock()
			defer handler.mu.Unlock()
			if len(handler.reasons) != len(c.want) || len(c.want) == 1 && handler.reasons[0] != c.want[0] {
				t.Fatalf("failure lines = %v, want %v", handler.reasons, c.want)
			}
		})
	}
}

// waitRouter returns once the router has stopped on its own.
func waitRouter(t *testing.T, router *peerquic.StreamRouter) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if stream, err := router.Accept(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("router did not stop: stream=%v err=%v", stream, err)
	}
}
