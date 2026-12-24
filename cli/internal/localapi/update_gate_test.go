package localapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// POST /v1/local/update-gate forwards paperboatd's gate requests to the worker (it closes file-transfer admission
// before a swap): the Paperboat service only, POST only, bounded, and a refusal comes back as 409 with its reason.
func TestUpdateGateRouteIsTheServicesAndForwardsTheWorkersAnswer(t *testing.T) {
	var forwarded []string
	server := &Server{config: ServerConfig{UpdateGate: func(_ context.Context, body []byte) ([]byte, error) {
		forwarded = append(forwarded, string(body))
		if strings.Contains(string(body), "drain") {
			return nil, errors.New("transfers still running")
		}
		return []byte(`{"target":{"scope":"standalone"}}`), nil
	}}}
	call := func(peer Peer, method, body string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.updateGate(recorder, httptest.NewRequest(method, UpdateGatePath, strings.NewReader(body)), "req", peer)
		return recorder
	}
	service, user, system := Peer{UID: 0}, Peer{UID: 1000}, Peer{SID: "S-1-5-18"}
	if answer := call(service, http.MethodPost, `{"operation":"target"}`); answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "standalone") {
		t.Fatalf("the service's request: %d %s", answer.Code, answer.Body)
	}
	if answer := call(system, http.MethodPost, `{"operation":"target"}`); answer.Code != http.StatusOK {
		t.Fatalf("SYSTEM's request: %d", answer.Code)
	}
	if answer := call(service, http.MethodPost, `{"operation":"drain"}`); answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), "transfers still running") {
		t.Fatalf("a refusal: %d %s", answer.Code, answer.Body)
	}
	forwardedBefore := len(forwarded)
	if answer := call(user, http.MethodPost, `{"operation":"target"}`); answer.Code != http.StatusForbidden {
		t.Fatalf("a login user closed transfer admission: %d", answer.Code)
	}
	if answer := call(service, http.MethodGet, ""); answer.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", answer.Code)
	}
	if answer := call(service, http.MethodPost, strings.Repeat("x", maxUpdateGateRequest+1)); answer.Code != http.StatusBadRequest {
		t.Fatalf("an oversized body: %d", answer.Code)
	}
	if len(forwarded) != forwardedBefore {
		t.Fatalf("refused requests reached the worker: %q", forwarded[forwardedBefore:])
	}
	server.config.UpdateGate = func(context.Context, []byte) ([]byte, error) { return nil, fmt.Errorf("work: %w", os.ErrNotExist) }
	if answer := call(service, http.MethodPost, `{}`); answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("no worker yet: %d, want 503 (nothing to drain), not a refusal", answer.Code)
	}
	server.config.UpdateGate = func(context.Context, []byte) ([]byte, error) {
		return nil, fmt.Errorf("work: %w", hostdproto.ErrUpdateGateNotReady)
	}
	if answer := call(service, http.MethodPost, `{}`); answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), `"code":"`+UpdateGateNotReadyCode+`"`) {
		t.Fatalf("a worker not ready (handover): %d %s, want 503 %s (wait), not a refusal", answer.Code, answer.Body, UpdateGateNotReadyCode)
	}
	server.config.UpdateGate = func(context.Context, []byte) ([]byte, error) {
		return nil, fmt.Errorf("work: %w", hostdproto.ErrUpdateGateDrainTimeout)
	}
	if answer := call(service, http.MethodPost, `{}`); answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"code":"`+UpdateGateDrainTimeoutCode+`"`) {
		t.Fatalf("a drain that timed out: %d %s", answer.Code, answer.Body)
	}
	server.config.UpdateGate = nil
	if answer := call(service, http.MethodPost, `{}`); answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("no gate: %d", answer.Code)
	}
}
