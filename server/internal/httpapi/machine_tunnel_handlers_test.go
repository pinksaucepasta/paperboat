package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunneldispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelv1"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

type fakeMachineTunnels struct {
	asked []tunneldispatch.Request
	err   error
}

func (f *fakeMachineTunnels) Create(_ context.Context, request tunneldispatch.Request) (string, error) {
	f.asked = append(f.asked, request)
	return "tun_1", f.err
}

type tunnelByID struct{ tunnelv1.API }

func (tunnelByID) GetTunnel(_ context.Context, request previewtunnelapi.RequestContext, id string) (tunnelv1.TunnelView, error) {
	return tunnelv1.TunnelView{ID: id, AccountID: request.Actor.AccountID, ETag: `"etag_1"`}, nil
}

func askMachineForTunnel(machines *fakeMachineTunnels, body, key string, signedIn bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, "/v1/machines/machine_1/tunnels", strings.NewReader(body))
	request.SetPathValue("machine_id", "machine_1")
	request.Header.Set("Idempotency-Key", key)
	if signedIn {
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "user_1"}}))
	}
	recorder := httptest.NewRecorder()
	allowed := func(ctx context.Context, account string) (workspace.Scope, bool, error) {
		scope, present := workspace.FromContext(ctx)
		if account != "user_1" || scope.ID == "not-mine" {
			return workspace.Scope{}, false, workspace.ErrForbidden
		}
		return scope, present, nil
	}
	machineTunnelCreate(machines, tunnelByID{}, allowed).ServeHTTP(recorder, request)
	return recorder
}

const machineTunnelBody = `{"workspace":"personal","name":"my-app","access_mode":"public","origin":{"scheme":"http","address":"localhost:3000"}}`

// The console's request goes to the named machine in the signed-in person's name, and the tunnel it made is the answer.
func TestMachineTunnelCreateAsksTheMachineForThePerson(t *testing.T) {
	machines := &fakeMachineTunnels{}
	recorder := askMachineForTunnel(machines, strings.Replace(machineTunnelBody, "{", `{"host_id":"machine_2",`, 1), "key_1", true)
	if recorder.Code != http.StatusCreated || !strings.Contains(recorder.Body.String(), `"id":"tun_1"`) || recorder.Header().Get("ETag") != `"etag_1"` {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body)
	}
	if len(machines.asked) != 1 {
		t.Fatalf("asked %d times", len(machines.asked))
	}
	asked := machines.asked[0]
	if asked.ActorID != "user_1" || asked.MachineID != "machine_1" || asked.TeamID != "" || asked.IdempotencyKey != "key_1" {
		t.Fatalf("asked %+v", asked)
	}
	if body := string(asked.Body); !strings.Contains(body, `"address":"localhost:3000"`) || strings.Contains(body, "host_id") {
		t.Fatalf("body = %s", body)
	}
}

func TestMachineTunnelCreateRefusesBeforeAskingAMachine(t *testing.T) {
	for name, tc := range map[string]struct {
		body, key string
		signedIn  bool
		status    int
	}{
		"signed out":     {machineTunnelBody, "key_1", false, http.StatusUnauthorized},
		"no key":         {machineTunnelBody, "", true, http.StatusBadRequest},
		"no workspace":   {strings.Replace(machineTunnelBody, `"workspace":"personal",`, "", 1), "key_1", true, http.StatusBadRequest},
		"another team":   {strings.Replace(machineTunnelBody, "personal", "not-mine", 1), "key_1", true, http.StatusForbidden},
		"a bad name":     {strings.Replace(machineTunnelBody, "my-app", "", 1), "key_1", true, http.StatusBadRequest},
		"a bad access":   {strings.Replace(machineTunnelBody, "public", "everyone", 1), "key_1", true, http.StatusBadRequest},
		"a bad scheme":   {strings.Replace(machineTunnelBody, `"scheme":"http"`, `"scheme":"file"`, 1), "key_1", true, http.StatusBadRequest},
		"not a document": {`[]`, "key_1", true, http.StatusBadRequest},
	} {
		machines := &fakeMachineTunnels{}
		if recorder := askMachineForTunnel(machines, tc.body, tc.key, tc.signedIn); recorder.Code != tc.status || len(machines.asked) != 0 {
			t.Errorf("%s: status=%d asked=%d body=%s", name, recorder.Code, len(machines.asked), recorder.Body)
		}
	}
}

func TestMachineTunnelCreatePassesTheRefusalOn(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		body   string
	}{
		{&tunneldispatch.Refusal{Status: 409, Code: "tunnel_name_conflict", Message: "That name is in use."}, http.StatusConflict, "That name is in use."},
		{tunneldispatch.ErrMachineOffline, http.StatusConflict, "machine_offline"},
		{errors.Join(tunneldispatch.ErrMachineUnreachable, errors.New("dial tcp 192.0.2.1")), http.StatusServiceUnavailable, "machine_unreachable"},
	} {
		recorder := askMachineForTunnel(&fakeMachineTunnels{err: tc.err}, machineTunnelBody, "key_1", true)
		if recorder.Code != tc.status || !strings.Contains(recorder.Body.String(), tc.body) || strings.Contains(recorder.Body.String(), "192.0.2.1") {
			t.Errorf("%v: status=%d body=%s", tc.err, recorder.Code, recorder.Body)
		}
	}
}
