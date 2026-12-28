package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
)

// An edge waits on this path to serve a new tunnel at once; unmounted, it found one only at its next look.
func TestEdgeTunnelChangesReachTheirHandler(t *testing.T) {
	router := NewRouter(Options{Config: config.Default(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), RuntimeCarrierAttachment: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })})
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, runtimewire.EdgeTunnelChangesPath, nil))
	if recorder.Code != http.StatusTeapot {
		t.Fatalf("status %d: %s", recorder.Code, recorder.Body)
	}
}
