package httpapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Golden run 2026-12-17: 69 WARN "peer network configuration unavailable" error="context canceled" were clients that
// went away mid-request. A cancelled request logs nothing; a real failure still warns.
func TestPeerNetworkErrorWarnsOnlyForLiveRequests(t *testing.T) {
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(previous)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled := httptest.NewRequest(http.MethodGet, "/v1/peer-network/config", nil).WithContext(ctx)
	peerNetworkError(httptest.NewRecorder(), cancelled, context.Canceled)
	if strings.Contains(buf.String(), "peer network configuration unavailable") {
		t.Fatalf("cancelled request warned: %q", buf.String())
	}

	// A server deadline (the timeout middleware) is a slow authority, not a client leaving: it still warns.
	expired, stop := context.WithTimeout(context.Background(), 0)
	defer stop()
	<-expired.Done()
	peerNetworkError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/peer-network/config", nil).WithContext(expired), context.DeadlineExceeded)
	if !strings.Contains(buf.String(), "peer network configuration unavailable") {
		t.Fatalf("deadline did not warn: %q", buf.String())
	}
	buf.Reset()
	peerNetworkError(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/peer-network/config", nil), errors.New("authority read failed"))
	if !strings.Contains(buf.String(), "peer network configuration unavailable") {
		t.Fatalf("live failure did not warn: %q", buf.String())
	}
}
