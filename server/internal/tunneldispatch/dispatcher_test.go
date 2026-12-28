package tunneldispatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

const testIssuer = "https://api.example.test"

func createRequest() Request {
	return Request{ActorID: "user_1", MachineID: "machine_1", IdempotencyKey: "key_1", RequestID: "request_1", CorrelationID: "correlation_1", Body: []byte(`{"name":"my-app"}`)}
}

func dispatcherTo(t *testing.T, handler func(http.ResponseWriter, *http.Request, *mint.Provider)) *Dispatcher {
	t.Helper()
	signer, err := mint.NewEphemeral(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r, signer) }))
	t.Cleanup(server.Close)
	return &Dispatcher{signer: signer, issuer: testIssuer, client: server.Client(), resolve: func(context.Context, Request, call) (route, error) {
		return route{EnvironmentID: "env_1", BaseURL: server.URL}, nil
	}}
}

// The machine gets the exact body with a credential for that machine, that person and that body.
func TestCreateSendsTheBodyWithACredentialBoundToIt(t *testing.T) {
	calls := 0
	dispatcher := dispatcherTo(t, func(w http.ResponseWriter, r *http.Request, signer *mint.Provider) {
		calls++
		body, _ := io.ReadAll(r.Body)
		digest := sha256.Sum256(body)
		claims, err := signer.VerifyCredential(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), testIssuer, "tunnel_create", time.Now().UTC())
		if err != nil {
			t.Fatalf("credential: %v", err)
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnel-creates" || string(body) != `{"name":"my-app"}` ||
			claims.MachineID != "machine_1" || claims.EnvironmentID != "env_1" || claims.UserID != "user_1" || claims.ActorID != "user_1" || claims.RequestHash != hex.EncodeToString(digest[:]) ||
			claims.OperationID == "" || claims.OperationID != r.Header.Get("X-Paperboat-Operation-Id") || claims.IdempotencyKey != "key_1" || r.Header.Get("Idempotency-Key") != "key_1" {
			t.Errorf("%s %s body=%s claims=%+v", r.Method, r.URL.Path, body, claims)
		}
		_, _ = w.Write([]byte(`{"tunnel_id":"tun_1"}`))
	})
	if id, err := dispatcher.Create(t.Context(), createRequest()); err != nil || id != "tun_1" || calls != 1 {
		t.Fatalf("id=%q err=%v calls=%d", id, err, calls)
	}
}

// A refusal of the machine's own create request comes back as it was; anything else is a machine that could not do it.
func TestCreateTellsARefusalFromAMachineThatFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		code   string // "" is unreachable
	}{
		"plan limit":            {422, `{"error":{"status":409,"code":"plan_limit","message":"You are at your limit.","details":{"limit":2}}}`, "plan_limit"},
		"our own machine proof": {422, `{"error":{"status":401,"code":"machine_identity_invalid","message":"no"}}`, ""},
		"a server fault":        {422, `{"error":{"status":500,"code":"internal_error","message":"no"}}`, ""},
		"a code that is none":   {422, `{"error":{"status":409,"code":"<b>","message":"no"}}`, ""},
		"an older pb":           {404, `404 page not found`, ""},
		"no tunnel":             {200, `{}`, ""},
		"too much":              {200, `{"tunnel_id":"` + strings.Repeat("a", maxAnswer) + `"}`, ""},
	} {
		dispatcher := dispatcherTo(t, func(w http.ResponseWriter, _ *http.Request, _ *mint.Provider) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		_, err := dispatcher.Create(t.Context(), createRequest())
		var refusal *Refusal
		if tc.code == "" && !errors.Is(err, ErrMachineUnreachable) || tc.code != "" && (!errors.As(err, &refusal) || refusal.Code != tc.code || refusal.Status != 409 || refusal.Details["limit"] != 2.0) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCreateAsksNoMachineThePersonMayNotUse(t *testing.T) {
	dispatcher := dispatcherTo(t, func(http.ResponseWriter, *http.Request, *mint.Provider) { t.Error("a machine was asked") })
	dispatcher.resolve = func(context.Context, Request, call) (route, error) { return route{}, ErrMachineOffline }
	if _, err := dispatcher.Create(t.Context(), createRequest()); !errors.Is(err, ErrMachineOffline) {
		t.Fatal(err)
	}
}
