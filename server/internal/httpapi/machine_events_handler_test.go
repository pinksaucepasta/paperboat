package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/apitokens"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	"github.com/pinksaucepasta/paperboat/server/internal/machineevents"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

const machineEventsIssuer = "https://api.example.test"

// verifyMachineEventsAnswer checks the answer header against the provider's published key and returns its claims.
func verifyMachineEventsAnswer(t *testing.T, provider *mint.Provider, header, body string) map[string]any {
	t.Helper()
	parts := strings.Split(header, ".")
	if len(parts) != 3 {
		t.Fatalf("answer header = %q", header)
	}
	var head struct {
		Type string `json:"typ"`
		KID  string `json:"kid"`
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[0])
	if err := json.Unmarshal(raw, &head); err != nil || head.Type != mint.MachineEventsType {
		t.Fatalf("answer header = %s", raw)
	}
	jwks, _ := provider.JWKSJSON()
	var trust struct {
		Keys []struct {
			KID string `json:"kid"`
			X   string `json:"x"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(jwks, &trust); err != nil {
		t.Fatal(err)
	}
	for _, key := range trust.Keys {
		public, _ := base64.RawURLEncoding.DecodeString(key.X)
		signature, _ := base64.RawURLEncoding.DecodeString(parts[2])
		if key.KID == head.KID && ed25519.Verify(public, []byte(parts[0]+"."+parts[1]), signature) {
			payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
			var claims map[string]any
			if err := json.Unmarshal(payload, &claims); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256([]byte(body))
			if claims["request_sha256"] != hex.EncodeToString(sum[:]) {
				t.Fatalf("answer is bound to another request: %v", claims["request_sha256"])
			}
			return claims
		}
	}
	t.Fatal("answer signature does not verify against the published trust document")
	return nil
}

func testMachineEventSigning(t *testing.T) (MachineEventSigning, *mint.Provider) {
	t.Helper()
	provider, err := mint.NewEphemeral(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	signing, err := NewMachineEventSigning(provider, machineEventsIssuer)
	if err != nil {
		t.Fatal(err)
	}
	return signing, provider
}

type machineEventWaiterFake struct {
	machine string
	known   map[string]int64
	maxWait time.Duration
	changed map[string]int64
	calls   int
	gone    bool
}

func (f *machineEventWaiterFake) Wait(ctx context.Context, machineID string, known map[string]int64, maxWait time.Duration) (map[string]int64, error) {
	f.calls++
	f.machine, f.known, f.maxWait = machineID, known, maxWait
	if f.gone {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.changed, nil
}

func TestMachineEventsWaitAuthenticatesAndAnswersChangesOrNothing(t *testing.T) {
	claims := controlplane.MachineRequestClaims{MachineID: "machine_01", UserID: "account_01", OperationID: "events_01", InstallationGeneration: 1}
	signing, provider := testMachineEventSigning(t)
	send := func(waiter *machineEventWaiterFake, verifier bootstrapVerifier, body string, mutate func(*http.Request)) *httptest.ResponseRecorder {
		handler := machineEventsWait(waiter, verifier, signing, nil)
		request := httptest.NewRequest(http.MethodPost, MachineEventsPath, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Paperboat-Machine-Identity", strings.Repeat("m", 48))
		request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
		request.Header.Set("Idempotency-Key", "events_01")
		if mutate != nil {
			mutate(request)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	body := `{"topics":{"previews":4,"machine_access":0}}`

	changed := &machineEventWaiterFake{changed: map[string]int64{"previews": 5}}
	if r := send(changed, bootstrapVerifier{claims: claims}, body, nil); r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"topics":{"previews":5}}` ||
		changed.machine != "machine_01" || changed.known["previews"] != 4 || changed.maxWait != machineevents.MaxWait {
		t.Fatalf("changed: status=%d body=%s waiter=%+v", r.Code, r.Body.String(), changed)
	} else if got := verifyMachineEventsAnswer(t, provider, r.Header().Get(MachineEventsAnswerHeader), body); got["kind"] != "changed" || got["sub"] != "machine_01" {
		t.Fatalf("changed answer claims = %v", got)
	}
	idle := &machineEventWaiterFake{changed: map[string]int64{}}
	if r := send(idle, bootstrapVerifier{claims: claims}, body, nil); r.Code != http.StatusNoContent || r.Body.Len() != 0 {
		t.Fatalf("no change: status=%d body=%q", r.Code, r.Body.String())
	} else if got := verifyMachineEventsAnswer(t, provider, r.Header().Get(MachineEventsAnswerHeader), body); got["kind"] != "unchanged" {
		t.Fatalf("unchanged answer must be signed too: %v", got)
	}
	// A host that hangs up before the answer is logged as 499, not as a silent 200.
	gone := &machineEventWaiterFake{gone: true}
	if r := send(gone, bootstrapVerifier{claims: claims}, body, func(r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		cancel()
		*r = *r.WithContext(ctx)
	}); r.Code != statusClientClosedRequest {
		t.Fatalf("client gone: status=%d", r.Code)
	}
	reject := func(name string, want int, verifier bootstrapVerifier, body string, mutate func(*http.Request)) {
		t.Helper()
		waiter := &machineEventWaiterFake{}
		if r := send(waiter, verifier, body, mutate); r.Code != want || waiter.calls != 0 {
			t.Errorf("%s: status=%d waited=%v, want %d and no wait (%s)", name, r.Code, waiter.calls != 0, want, r.Body.String())
		}
	}
	reject("wrong content type", http.StatusUnsupportedMediaType, bootstrapVerifier{claims: claims}, body, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	reject("no topics field", http.StatusBadRequest, bootstrapVerifier{claims: claims}, `{}`, nil)
	reject("unknown topic", http.StatusBadRequest, bootstrapVerifier{claims: claims}, `{"topics":{"billing":1}}`, nil)
	reject("negative generation", http.StatusBadRequest, bootstrapVerifier{claims: claims}, `{"topics":{"previews":-1}}`, nil)
	reject("no proof", http.StatusUnauthorized, bootstrapVerifier{claims: claims}, body, func(r *http.Request) { r.Header.Del("X-Paperboat-Machine-Proof") })
	other := claims
	other.OperationID = "another_operation"
	reject("proof for another operation", http.StatusForbidden, bootstrapVerifier{claims: other}, body, nil)
	other = claims
	other.MachineID = ""
	reject("no machine in the proof", http.StatusForbidden, bootstrapVerifier{claims: other}, body, nil)
}

type machineLookupFake struct{ owner, machine string }

func (f machineLookupFake) Get(_ context.Context, userID, machineID string) (usermachines.UserMachine, error) {
	if userID != f.owner || machineID != f.machine {
		return usermachines.UserMachine{}, usermachines.ErrNotFound
	}
	return usermachines.UserMachine{ID: machineID}, nil
}

func TestMachineEventsWaitForUserIsLimitedToTheUsersOwnMachine(t *testing.T) {
	signing, _ := testMachineEventSigning(t)
	send := func(user, machine string) (*httptest.ResponseRecorder, *machineEventWaiterFake) {
		waiter := &machineEventWaiterFake{changed: map[string]int64{"inventory": 3}}
		mux := http.NewServeMux()
		mux.Handle("POST /v1/machines/{machine_id}/events/wait", machineEventsWaitForUser(machineLookupFake{owner: "account_01", machine: "machine_01"}, waiter, signing))
		request := httptest.NewRequest(http.MethodPost, "/v1/machines/"+machine+"/events/wait", strings.NewReader(`{"topics":{"inventory":1}}`))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: user}}))
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, request)
		return response, waiter
	}
	if r, waiter := send("account_01", "machine_01"); r.Code != http.StatusOK || waiter.machine != "machine_01" || waiter.known["inventory"] != 1 {
		t.Fatalf("own machine: status=%d body=%s waiter=%+v", r.Code, r.Body.String(), waiter)
	}
	for name, args := range map[string][2]string{"another account": {"account_02", "machine_01"}, "another machine": {"account_01", "machine_02"}} {
		if r, waiter := send(args[0], args[1]); r.Code != http.StatusNotFound || waiter.calls != 0 {
			t.Errorf("%s: status=%d waited=%v, want 404 and no wait", name, r.Code, waiter.calls != 0)
		}
	}
	for path, want := range map[string]bool{MachineEventsPath: true, "/v1/machines/machine_01/events/wait": true, "/v1/machines/a/b/events/wait": false, "/v1/machines/machine_01": false} {
		if isMachineEventsWait(path) != want {
			t.Errorf("isMachineEventsWait(%q) = %v, want %v", path, !want, want)
		}
	}
}

// An answer that cannot be signed is not sent unsigned: the wait fails closed with a retryable error.
func TestMachineEventsFailClosedWithoutSigning(t *testing.T) {
	claims := controlplane.MachineRequestClaims{MachineID: "machine_01", UserID: "account_01", OperationID: "events_01", InstallationGeneration: 1}
	handler := machineEventsWait(&machineEventWaiterFake{changed: map[string]int64{"previews": 5}}, bootstrapVerifier{claims: claims}, MachineEventSigning{}, nil)
	request := httptest.NewRequest(http.MethodPost, MachineEventsPath, strings.NewReader(`{"topics":{"previews":4}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Paperboat-Machine-Identity", strings.Repeat("m", 48))
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
	request.Header.Set("Idempotency-Key", "events_01")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || response.Header().Get(MachineEventsAnswerHeader) != "" || strings.Contains(response.Body.String(), `"topics"`) {
		t.Fatalf("unsigned answer: status=%d header=%q body=%s", response.Code, response.Header().Get(MachineEventsAnswerHeader), response.Body.String())
	}
}

type bootstrapVerifier struct {
	claims controlplane.MachineRequestClaims
}

func (v bootstrapVerifier) VerifyMachineRequest(context.Context, string, []byte, string, string, []byte) (controlplane.MachineRequestClaims, error) {
	return v.claims, nil
}

type presenceFake struct {
	machines []string
	err      error
}

func (f *presenceFake) TouchMachinePresence(_ context.Context, machineID string) error {
	f.machines = append(f.machines, machineID)
	return f.err
}

// The held wait is the machine's presence signal: each wait of a verified machine identity records it, and a failing
// record does not fail the wait.
func TestMachineEventsWaitRecordsPresenceAndSurvivesAFailingRecord(t *testing.T) {
	claims := controlplane.MachineRequestClaims{MachineID: "machine_01", UserID: "account_01", OperationID: "events_01", InstallationGeneration: 1}
	signing, _ := testMachineEventSigning(t)
	for _, failing := range []bool{false, true} {
		presence := &presenceFake{}
		if failing {
			presence.err = errors.New("database unavailable")
		}
		handler := machineEventsWait(&machineEventWaiterFake{changed: map[string]int64{"previews": 5}}, bootstrapVerifier{claims: claims}, signing, presence)
		request := httptest.NewRequest(http.MethodPost, MachineEventsPath, strings.NewReader(`{"topics":{"previews":4}}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Paperboat-Machine-Identity", strings.Repeat("m", 48))
		request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
		request.Header.Set("Idempotency-Key", "events_01")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK || len(presence.machines) != 1 || presence.machines[0] != "machine_01" {
			t.Fatalf("failing=%v: status=%d recorded=%v", failing, response.Code, presence.machines)
		}
	}
}

type accountEventWaiterFake struct {
	account string
	known   map[string]int64
	maxWait time.Duration
	changed map[string]int64
	err     error
	calls   int
}

func (f *accountEventWaiterFake) WaitAccount(_ context.Context, account string, known map[string]int64, maxWait time.Duration) (map[string]int64, error) {
	f.calls++
	f.account, f.known, f.maxWait = account, known, maxWait
	return f.changed, f.err
}

// An API token (directly, or as a session started from one) and a workspace selector are refused before any wait; the
// per-account cap answers 429 with Retry-After and a stable code.
func TestAccountEventsWaitRefusesTokensWorkspacesAndTooManyWaits(t *testing.T) {
	send := func(waiter *accountEventWaiterFake, target string, who principal, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, who))
		response := httptest.NewRecorder()
		accountEventsWait(waiter).ServeHTTP(response, request)
		return response
	}
	user := auth.User{ID: "account_01"}
	for name, who := range map[string]principal{
		"api token":               {User: user, APIToken: &apitokens.Principal{TokenID: "tok_01"}},
		"session from an api key": {User: user, Client: &auth.ClientPrincipal{User: user, APITokenID: "tok_01"}},
	} {
		waiter := &accountEventWaiterFake{}
		if r := send(waiter, AccountEventsPath, who, `{"topics":{}}`); r.Code != http.StatusForbidden || waiter.calls != 0 || !strings.Contains(r.Body.String(), "device_session_required") {
			t.Errorf("%s: status=%d waited=%v body=%s, want 403 device_session_required and no wait", name, r.Code, waiter.calls != 0, r.Body.String())
		}
	}
	device := principal{User: user, Client: &auth.ClientPrincipal{User: user}}
	waiter := &accountEventWaiterFake{}
	if r := send(waiter, AccountEventsPath+"?workspace=personal", device, `{"topics":{}}`); r.Code != http.StatusBadRequest || waiter.calls != 0 {
		t.Errorf("workspace selector: status=%d waited=%v, want 400 and no wait", r.Code, waiter.calls != 0)
	}
	if r := send(waiter, AccountEventsPath, device, `{"topics":{},"workspace":"team_a"}`); r.Code != http.StatusBadRequest || waiter.calls != 0 {
		t.Errorf("unknown body field: status=%d waited=%v, want 400 and no wait", r.Code, waiter.calls != 0)
	}
	full := &accountEventWaiterFake{err: machineevents.ErrTooManyWaits}
	if r := send(full, AccountEventsPath, device, `{"topics":{}}`); r.Code != http.StatusTooManyRequests || r.Header().Get("Retry-After") == "" || !strings.Contains(r.Body.String(), "account_events_limit") {
		t.Errorf("too many waits: status=%d retry-after=%q body=%s", r.Code, r.Header().Get("Retry-After"), r.Body.String())
	}
	// Only a POST skips the request timeout.
	if isStreamingRoute(httptest.NewRequest(http.MethodGet, AccountEventsPath, nil)) || !isStreamingRoute(httptest.NewRequest(http.MethodPost, AccountEventsPath, nil)) {
		t.Error("the account wait skips the request timeout for a GET, or does not for a POST")
	}
}

// The account wait answers for the authenticated account only, with the account's topics only, and bounds its input.
func TestAccountEventsWaitIsLimitedToThePrincipalsAccountAndTopics(t *testing.T) {
	send := func(waiter *accountEventWaiterFake, body string, authenticated bool, mutate func(*http.Request)) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, AccountEventsPath, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if authenticated {
			request = request.WithContext(context.WithValue(request.Context(), authContextKey{}, principal{User: auth.User{ID: "account_01"}}))
		}
		if mutate != nil {
			mutate(request)
		}
		response := httptest.NewRecorder()
		accountEventsWait(waiter).ServeHTTP(response, request)
		return response
	}
	changed := &accountEventWaiterFake{changed: map[string]int64{"inventory": 7}}
	if r := send(changed, `{"topics":{"inventory":3,"team_inbox":0}}`, true, nil); r.Code != http.StatusOK || strings.TrimSpace(r.Body.String()) != `{"topics":{"inventory":7}}` ||
		changed.account != "account_01" || changed.known["inventory"] != 3 || changed.maxWait != machineevents.MaxWait || r.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("changed: status=%d body=%s waiter=%+v", r.Code, r.Body.String(), changed)
	}
	if r := send(&accountEventWaiterFake{changed: map[string]int64{}}, `{"topics":{}}`, true, nil); r.Code != http.StatusNoContent || r.Body.Len() != 0 {
		t.Fatalf("no change: status=%d body=%q", r.Code, r.Body.String())
	}
	reject := func(name string, status int, body string, authenticated bool, mutate func(*http.Request)) {
		t.Helper()
		waiter := &accountEventWaiterFake{}
		if r := send(waiter, body, authenticated, mutate); r.Code != status || waiter.calls != 0 {
			t.Errorf("%s: status=%d waited=%v, want %d and no wait", name, r.Code, waiter.calls != 0, status)
		}
	}
	reject("unauthenticated", http.StatusUnauthorized, `{"topics":{}}`, false, nil)
	reject("wrong content type", http.StatusUnsupportedMediaType, `{"topics":{}}`, true, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	reject("no topics field", http.StatusBadRequest, `{}`, true, nil)
	reject("unknown topic", http.StatusBadRequest, `{"topics":{"billing":1}}`, true, nil)
	reject("a host-only topic", http.StatusBadRequest, `{"topics":{"config":1}}`, true, nil)
	reject("negative generation", http.StatusBadRequest, `{"topics":{"inventory":-1}}`, true, nil)
	reject("trailing data", http.StatusBadRequest, `{"topics":{}} {}`, true, nil)
	reject("oversized body", http.StatusBadRequest, `{"topics":{},"pad":"`+strings.Repeat("a", machineEventsBodyLimit)+`"}`, true, nil)
	if !isMachineEventsWait(AccountEventsPath) {
		t.Error("the account wait would be cut by the request timeout")
	}
}
