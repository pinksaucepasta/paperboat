package localapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// GET /v1/local/identity answers the provider's machine and sign-in state; a bad ID, another method or no provider
// is refused.
func TestIdentityRoute(t *testing.T) {
	answer := LocalIdentity{MachineID: "um_1", Generation: 3, SignedIn: true}
	var fail error
	server := &Server{config: ServerConfig{Timeout: time.Second, Identity: func(context.Context) (LocalIdentity, error) { return answer, fail }}}
	get := func(method string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.identity(recorder, httptest.NewRequest(method, "http://paperboat.local/v1/local/identity", nil), "req_1")
		return recorder
	}
	recorder := get(http.MethodGet)
	var got LocalIdentity
	if recorder.Code != http.StatusOK || recorder.Header().Get("X-Paperboat-Protocol") != ProtocolV1 || json.Unmarshal(recorder.Body.Bytes(), &got) != nil || got != answer {
		t.Fatalf("identity = %d %q", recorder.Code, recorder.Body)
	}
	if get(http.MethodPost).Code != http.StatusMethodNotAllowed {
		t.Fatal("POST was accepted")
	}
	answer = LocalIdentity{MachineID: "um 1\n"}
	if get(http.MethodGet).Code != http.StatusServiceUnavailable {
		t.Fatal("an unsafe machine ID was served")
	}
	answer, fail = LocalIdentity{}, errors.New("no state")
	if get(http.MethodGet).Code != http.StatusServiceUnavailable {
		t.Fatal("a provider failure was served")
	}
	server.config.Identity = nil
	if get(http.MethodGet).Code != http.StatusBadRequest {
		t.Fatal("no provider was served")
	}
}
