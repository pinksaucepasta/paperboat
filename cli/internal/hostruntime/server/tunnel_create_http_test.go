package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

const tunnelCreateBody = `{"workspace":"personal","name":"my-app","access_mode":"private","origin":{"scheme":"http","address":"localhost:3000"}}`

func tunnelCreateClaims() auth.Claims {
	digest := sha256.Sum256([]byte(tunnelCreateBody))
	return auth.Claims{CredentialClass: "tunnel_create", Subject: "usr_1", UserID: "usr_1", ActorID: "usr_1", AccountID: "usr_1", MachineID: "machine_1",
		OperationID: "operation_1", IdempotencyKey: "key_1", RequestHash: hex.EncodeToString(digest[:]), ExpiresAt: 4102444800}
}

func tunnelCreateCall(t *testing.T, claims auth.Claims, body string, create TunnelCreator) *httptest.ResponseRecorder {
	t.Helper()
	handler, err := NewTunnelCreateHandler(TunnelCreateHandlerConfig{MachineID: "machine_1", Create: create, Authorizer: func(token string) (Authorizer, error) {
		return authorizerFunc(func(_ context.Context, frame protocol.Frame) (Authorization, error) {
			if token != "single-use-proof" || frame.Capability != TunnelCreateCapability || frame.OperationID != "operation_1" {
				t.Errorf("frame = %+v", frame)
			}
			return Authorization{MachineID: claims.MachineID, Value: claims}, nil
		}), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/v1/tunnel-creates", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer single-use-proof")
	request.Header.Set("X-Paperboat-Operation-Id", "operation_1")
	request.Header.Set("Idempotency-Key", "key_1")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// The machine creates exactly the tunnel the credential is for, with its own request, and says what came of it.
func TestTunnelCreateHandlerCreatesTheTunnelTheCredentialIsBoundTo(t *testing.T) {
	var asked api.TunnelCreateInput
	created := func(answer api.TunnelMutation, err error) TunnelCreator {
		return func(_ context.Context, input api.TunnelCreateInput, key, askedBy string) (api.TunnelMutation, error) {
			if key != "key_1" || askedBy != "single-use-proof" {
				t.Errorf("idempotency key = %q, asked by %q", key, askedBy)
			}
			asked = input
			return answer, err
		}
	}
	for name, tc := range map[string]struct {
		answer api.TunnelMutation
		err    error
		status int
		body   string
	}{
		"created":              {api.TunnelMutation{Tunnel: api.Tunnel{ID: "tun_1"}}, nil, http.StatusOK, `{"tunnel_id":"tun_1"}`},
		"still being created":  {api.TunnelMutation{Operation: api.TunnelOperation{ResourceID: "tun_1"}}, api.ErrMachineAuthReadRequiresClientSession, http.StatusOK, `{"tunnel_id":"tun_1"}`},
		"refused by the plan":  {api.TunnelMutation{}, &api.APIError{Status: 409, Code: "plan_limit", Message: "client words", ServerMessage: "You are at your limit."}, http.StatusUnprocessableEntity, `"message":"You are at your limit.","status":409`},
		"credential of ours":   {api.TunnelMutation{}, &api.APIError{Status: 401, Code: "machine_identity_invalid"}, http.StatusBadGateway, "tunnel_create_failed"},
		"server not reachable": {api.TunnelMutation{}, errors.New("dial tcp 192.0.2.1: refused"), http.StatusBadGateway, "tunnel_create_failed"},
	} {
		recorder := tunnelCreateCall(t, tunnelCreateClaims(), tunnelCreateBody, created(tc.answer, tc.err))
		if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.body) || strings.Contains(recorder.Body.String(), "192.0.2.1") {
			t.Errorf("%s: status=%d body=%s", name, recorder.Code, recorder.Body)
		}
	}
	if asked.Name != "my-app" || asked.AccessMode != "private" || asked.Workspace != "personal" || asked.Origin.Address != "localhost:3000" {
		t.Fatalf("created %+v", asked)
	}
}

func TestTunnelCreateHandlerRefusesAnythingTheCredentialDoesNotName(t *testing.T) {
	never := func(context.Context, api.TunnelCreateInput, string, string) (api.TunnelMutation, error) {
		t.Error("a tunnel was created")
		return api.TunnelMutation{}, nil
	}
	for name, change := range map[string]func(*auth.Claims){
		"another class":      func(c *auth.Claims) { c.CredentialClass = "file_transfer" },
		"another machine":    func(c *auth.Claims) { c.MachineID = "machine_2" },
		"another operation":  func(c *auth.Claims) { c.OperationID = "operation_2" },
		"another request":    func(c *auth.Claims) { c.IdempotencyKey = "key_2" },
		"another body":       func(c *auth.Claims) { c.RequestHash = strings.Repeat("0", 64) },
		"no body named":      func(c *auth.Claims) { c.RequestHash = "" },
		"someone else's ask": func(c *auth.Claims) { c.ActorID = "usr_2" },
	} {
		claims := tunnelCreateClaims()
		change(&claims)
		if recorder := tunnelCreateCall(t, claims, tunnelCreateBody, never); recorder.Code != http.StatusForbidden {
			t.Errorf("%s: status=%d", name, recorder.Code)
		}
	}
	if recorder := tunnelCreateCall(t, tunnelCreateClaims(), strings.Replace(tunnelCreateBody, "3000", "22", 1), never); recorder.Code != http.StatusForbidden {
		t.Errorf("a changed body: status=%d", recorder.Code)
	}
}
