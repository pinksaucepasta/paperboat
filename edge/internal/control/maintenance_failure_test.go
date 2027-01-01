package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// A request can be the first to hear of maintenance, before a heartbeat told this node. It is not a failed request.
func TestMaintenanceAnswerIsNoControlFailure(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"code":"`+maintenance.Code+`","details":{}}}`)
	}))
	defer server.Close()
	client, err := NewHTTPClient(HTTPConfig{BaseURL: server.URL, Credential: testControlCredential, Client: server.Client(), Timeout: time.Second,
		ControlFailure: func(_ context.Context, call, _ string, _ error) { t.Errorf("%s was reported as failed", call) }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.JWKS(context.Background()); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("trust document: %v", err)
	}
	if _, err = client.Peers(context.Background(), "node_a", "epoch_a"); !errors.Is(err, ErrMaintenance) {
		t.Fatalf("peers: %v", err)
	}
}
