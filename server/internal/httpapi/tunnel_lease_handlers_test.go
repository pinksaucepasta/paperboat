package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnellease"
	"github.com/pinksaucepasta/paperboat/server/internal/tunnelstore"
)

type fakeTunnelLeaseAPI struct {
	create        tunnellease.CreateResult
	renew         tunnellease.LeaseResult
	renewOwner    string
	temporary     bool
	stop          tunnellease.StopResult
	err           error
	createRequest tunnellease.CreateRequest
	createActor   tunnelapi.Actor
	mutation      tunnellease.MutationRequest
}

func (f *fakeTunnelLeaseAPI) Create(_ context.Context, asked tunnelapi.RequestContext, request tunnellease.CreateRequest) (tunnellease.CreateResult, error) {
	f.createRequest, f.createActor = request, asked.Actor
	return f.create, f.err
}

func (f *fakeTunnelLeaseAPI) Temporary(context.Context, string) (bool, error) {
	return f.temporary, f.err
}

func (f *fakeTunnelLeaseAPI) Renew(_ context.Context, _ tunnelapi.RequestContext, _, ownerSessionID string) (tunnellease.LeaseResult, error) {
	f.renewOwner = ownerSessionID
	return f.renew, f.err
}

func (f *fakeTunnelLeaseAPI) Stop(_ context.Context, _ tunnelapi.RequestContext, _ string, mutation tunnellease.MutationRequest) (tunnellease.StopResult, error) {
	f.mutation = mutation
	return f.stop, f.err
}

type fakeLeaseMachineVerifier struct {
	claims       controlplane.MachineRequestClaims
	err          error
	method, path string
	body         []byte
}

func (f *fakeLeaseMachineVerifier) VerifyMachineRequest(_ context.Context, _ string, _ []byte, method, path string, body []byte) (controlplane.MachineRequestClaims, error) {
	f.method, f.path, f.body = method, path, append([]byte(nil), body...)
	if f.err != nil {
		return controlplane.MachineRequestClaims{}, f.err
	}
	return f.claims, nil
}

func tunnelLeaseHandlerRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.SetPathValue("tunnel_id", "prv_1")
	ctx := context.WithValue(request.Context(), authContextKey{}, principal{
		User:   auth.User{ID: "acct_1", Role: auth.Role("user")},
		Client: &auth.ClientPrincipal{SessionID: "machine_1", Scopes: []string{"tunnels:read", "tunnels:write"}},
	})
	ctx = serverdiagnostics.WithRequestID(ctx, "req_1")
	ctx = serverdiagnostics.WithCorrelationID(ctx, "cor_1")
	return request.WithContext(ctx)
}

func validLeaseMachineVerifier() *fakeLeaseMachineVerifier {
	return &fakeLeaseMachineVerifier{claims: controlplane.MachineRequestClaims{
		UserID: "acct_1", MachineID: "machine_1", InstallationGeneration: 1, OperationID: "op_1",
	}}
}

func TestTunnelLeaseCreateHandlerReturnsCanonicalOperationForPendingWork(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	service := &fakeTunnelLeaseAPI{create: tunnellease.CreateResult{
		Tunnel:    tunnellease.Tunnel{ID: "prv_1"},
		Operation: tunnelapi.Operation{Schema: tunnellease.Schema, Kind: "operation", ID: "op_1", ResourceKind: "tunnel", ResourceID: "prv_1", Phase: "connecting", State: "running", Progress: 60, CorrelationID: "cor_1", CreatedAt: now, UpdatedAt: now}, ETag: `"ptv1:tunnel:prHZMQ:1"`,
	}}
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{"origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("ETag") == "" || recorder.Header().Get("If-Match") != "" {
		t.Fatalf("response concurrency headers = %#v", recorder.Header())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store, no-transform" {
		t.Fatalf("cache control = %q", got)
	}
	if recorder.Header().Get("Location") != "/v1/operations/op_1" {
		t.Fatalf("location = %q", recorder.Header().Get("Location"))
	}
	if recorder.Header().Get("X-Paperboat-Operation-ID") != "op_1" {
		t.Fatalf("operation header = %q", recorder.Header().Get("X-Paperboat-Operation-ID"))
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Data["kind"] != "operation" || envelope.Data["resource_kind"] != "tunnel" || envelope.Data["lease"] != nil {
		t.Fatalf("non-canonical pending response = %#v", envelope.Data)
	}
	if service.createRequest.AccessMode != "" || service.createRequest.RequestHash == ([32]byte{}) {
		t.Fatalf("request normalization/hash = %#v", service.createRequest)
	}
}

// A temporary tunnel serves one web address that Paperboat picks: what only a lasting one has is refused, not dropped.
func TestTemporaryTunnelCreateRefusesWhatOnlyALastingOneHas(t *testing.T) {
	for _, field := range []string{`"name":"web"`, `"subdomain":"web"`, `"region":"eu"`, `"udp_origin":{"scheme":"udp","address":"127.0.0.1:53"}`} {
		service := &fakeTunnelLeaseAPI{}
		request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{`+field+`,"origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
		request.Header.Set("Idempotency-Key", "create_1")
		recorder := httptest.NewRecorder()
		tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest || service.createRequest.OwnerMachineID != "" {
			t.Fatalf("%s: status = %d, body = %s", field, recorder.Code, recorder.Body.String())
		}
	}
}

// The one create route makes a temporary tunnel for a document with a lease and a lasting one for any other.
func TestTunnelCreateGoesByTheLease(t *testing.T) {
	answer := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			fmt.Fprintf(w, "%s %s", name, body)
		})
	}
	for body, want := range map[string]string{`{"lease":{"owner_machine_id":"m"}}`: "temporary", `{"name":"web"}`: "lasting", `{"lease":`: "lasting", "": "lasting"} {
		recorder := httptest.NewRecorder()
		tunnelCreateByLifetime(answer("temporary"), answer("lasting")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/tunnels", strings.NewReader(body)))
		if recorder.Body.String() != want+" "+body {
			t.Errorf("%q reached %q, want %s with the exact body", body, recorder.Body.String(), want)
		}
	}
}

// File tunnels come only from sharing an Inbox file, which checks the file's size.
func TestTunnelLeaseCreateHandlerRefusesFileTargets(t *testing.T) {
	service := &fakeTunnelLeaseAPI{}
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{"origin":{"scheme":"file","address":"0123456789abcdef"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || service.createRequest.OwnerMachineID != "" {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestTunnelLeaseCreateHandlerReturnsOperationHeaderForReadyReplay(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	service := &fakeTunnelLeaseAPI{create: tunnellease.CreateResult{
		Tunnel:    tunnellease.Tunnel{ID: "prv_1"},
		Operation: tunnelapi.Operation{Schema: tunnellease.Schema, Kind: "operation", ID: "op_1", ResourceKind: "tunnel", ResourceID: "prv_1", Phase: "ready", State: "succeeded", Progress: 100, CorrelationID: "cor_1", CreatedAt: now, UpdatedAt: now}, ETag: `"ptv1:tunnel:prHZMQ:2"`,
	}}
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{"origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("X-Paperboat-Operation-ID") != "op_1" {
		t.Fatalf("operation header = %q", recorder.Header().Get("X-Paperboat-Operation-ID"))
	}
	if strings.Contains(recorder.Body.String(), `"operation_id"`) {
		t.Fatal("ready response leaked operation_id into the resource")
	}
}

func TestTunnelLeaseCreateHandlerIgnoresVanityEndpoint(t *testing.T) {
	service := &fakeTunnelLeaseAPI{}
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{"endpoint":"https://custom.tunnel.example.test","origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted || strings.Contains(recorder.Body.String(), "custom.tunnel") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if service.createRequest.OwnerMachineID != "machine_1" || strings.Contains(fmt.Sprintf("%+v", service.createRequest), "custom.tunnel") {
		t.Fatal("vanity endpoint reached the service")
	}
	for _, body := range []string{"null", `{} {}`} {
		service = &fakeTunnelLeaseAPI{}
		request = tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", body)
		request.Header.Set("Idempotency-Key", "create_1")
		recorder = httptest.NewRecorder()
		tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %q status = %d, body = %s", body, recorder.Code, recorder.Body.String())
		}
	}
}

func machineLeaseMutationRequest(method, target, body string) *http.Request {
	request := tunnelLeaseHandlerRequest(method, target, body)
	request.Header.Set("Authorization", "Bearer machine-identity")
	request.Header.Set("X-Paperboat-Machine-Identity", "machine-identity")
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
	request.Header.Set("If-Match", `"ptv1:tunnel:cHJ2XzE:1"`)
	request.Header.Set("Idempotency-Key", "op_1")
	return request
}

func TestTunnelLeaseStopAcceptsMachineProof(t *testing.T) {
	service := &fakeTunnelLeaseAPI{
		stop: tunnellease.StopResult{Tunnel: tunnellease.Tunnel{ID: "prv_1"}, ETag: `"ptv1:tunnel:cHJ2XzE:2"`},
	}
	verifier := validLeaseMachineVerifier()

	stopRequest := machineLeaseMutationRequest(http.MethodDelete, "/v1/tunnels/prv_1", "")
	stopResponse := httptest.NewRecorder()
	tunnelLeaseStop(service, verifier).ServeHTTP(stopResponse, stopRequest)
	if stopResponse.Code != http.StatusOK {
		t.Fatalf("machine stop status = %d, body = %s", stopResponse.Code, stopResponse.Body.String())
	}
	if verifier.method != http.MethodDelete || verifier.path != "/v1/tunnels/prv_1" || len(verifier.body) != 0 {
		t.Fatalf("machine stop proof binding = method %q path %q body %q", verifier.method, verifier.path, verifier.body)
	}
}

func TestTunnelLeaseMachineMutationRejectsInvalidProofBeforeService(t *testing.T) {
	for _, test := range []struct {
		name    string
		method  string
		handler func(*fakeTunnelLeaseAPI, machineRequestVerifier) http.Handler
		target  string
		body    string
	}{
		{name: "renew", method: http.MethodPost, handler: func(service *fakeTunnelLeaseAPI, verifier machineRequestVerifier) http.Handler {
			return tunnelLeaseRenewBatch(service, verifier)
		}, target: "/v1/tunnel-lease-renewals", body: `{"renewals":[{"tunnel_id":"prv_1","owner_session_id":"session_1"}]}`},
		{name: "stop", method: http.MethodDelete, handler: func(service *fakeTunnelLeaseAPI, verifier machineRequestVerifier) http.Handler {
			return tunnelLeaseStop(service, verifier)
		}, target: "/v1/tunnels/prv_1", body: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, invalid := range []struct {
				name     string
				mutate   func(*http.Request)
				verifier *fakeLeaseMachineVerifier
			}{
				{name: "malformed", mutate: func(request *http.Request) {
					request.Header.Set("X-Paperboat-Machine-Proof", "not-base64")
				}, verifier: validLeaseMachineVerifier()},
				{name: "wrong-operation", mutate: func(*http.Request) {}, verifier: &fakeLeaseMachineVerifier{claims: controlplane.MachineRequestClaims{
					UserID: "acct_1", MachineID: "machine_1", InstallationGeneration: 1, OperationID: "other-operation",
				}}},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					service := &fakeTunnelLeaseAPI{}
					request := machineLeaseMutationRequest(test.method, test.target, test.body)
					invalid.mutate(request)
					recorder := httptest.NewRecorder()
					test.handler(service, invalid.verifier).ServeHTTP(recorder, request)
					if recorder.Code != http.StatusUnauthorized {
						t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
					}
					if service.mutation.RequestHash != ([32]byte{}) {
						t.Fatal("service was called for invalid machine proof")
					}
				})
			}
		})
	}
}

func TestTunnelMachineAuthBypassesClientAuthForMachineProof(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodDelete, "/v1/tunnels/prv_1", strings.NewReader("{}"))
	request.Header.Set("X-Paperboat-Machine-Identity", "machine-identity")
	request.Header.Set("X-Paperboat-Machine-Proof", "proof")
	recorder := httptest.NewRecorder()
	tunnelMachineAuth(nil, nil, next).ServeHTTP(recorder, request)
	if !called || recorder.Code != http.StatusNoContent {
		t.Fatalf("machine mutation wrapper status=%d called=%v", recorder.Code, called)
	}
}

func TestTunnelLeaseStopEmptyAndObjectBodiesAreTheSameRequest(t *testing.T) {
	service := &fakeTunnelLeaseAPI{stop: tunnellease.StopResult{Tunnel: tunnellease.Tunnel{ID: "prv_1"}, ETag: `"ptv1:tunnel:cHJ2XzE:2"`}}
	newRequest := func(body string) *http.Request {
		request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels/prv_1/lease/stop", body)
		request.Header.Set("If-Match", `"ptv1:tunnel:cHJ2XzE:1"`)
		request.Header.Set("Idempotency-Key", "stop_1")
		return request
	}
	first := httptest.NewRecorder()
	tunnelLeaseStop(service, nil).ServeHTTP(first, newRequest(""))
	if first.Code != http.StatusOK {
		t.Fatalf("empty stop status = %d, body = %s", first.Code, first.Body.String())
	}
	firstMutation := service.mutation
	second := httptest.NewRecorder()
	tunnelLeaseStop(service, nil).ServeHTTP(second, newRequest("{}"))
	if second.Code != http.StatusOK {
		t.Fatalf("object stop status = %d, body = %s", second.Code, second.Body.String())
	}
	if service.mutation != firstMutation || firstMutation.IdempotencyKey != "stop_1" {
		t.Fatalf("empty and object stops differ: first=%+v second=%+v", firstMutation, service.mutation)
	}
}

func TestTunnelLeasePureOwnerDenialRemainsForbidden(t *testing.T) {
	request := tunnelLeaseHandlerRequest(http.MethodGet, "/v1/tunnels/prv_1", "")
	recorder := httptest.NewRecorder()
	writeTunnelError(recorder, request, tunnelstore.ErrOwnerNotFound)
	var response ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusForbidden || response.Error.Code != "forbidden" || response.Error.Outcome != "unchanged" {
		t.Fatalf("pure owner denial = %d %+v", recorder.Code, response.Error)
	}
}

func TestTunnelLeaseMixedOwnerDenialAndOperationalCauseStaysUncertain(t *testing.T) {
	store := &supportTestStore{}
	reports, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = reports.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels/prv_1", "{}")
	reference := supportreport.NewReference()
	request.Header.Set("Support-Reference", reference)
	recorder := httptest.NewRecorder()
	cause := syscall.EIO
	mixedErr := errors.Join(tunnelstore.ErrOwnerNotFound, cause)
	handler := supportMiddleware(reports, slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeTunnelError(w, r, mixedErr)
	}))
	handler.ServeHTTP(recorder, request)
	var response ErrorResponse
	if decodeErr := json.Unmarshal(recorder.Body.Bytes(), &response); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if recorder.Code != http.StatusInternalServerError || response.Error.Code != "internal_error" || response.Error.Outcome != "uncertain" || response.Error.Retryable == nil || !*response.Error.Retryable || response.Error.RepairAction != "retry" {
		t.Fatalf("mixed owner/database error = %d %+v", recorder.Code, response.Error)
	}
	if strings.Contains(recorder.Body.String(), "input/output error") || !errors.Is(mixedErr, cause) {
		t.Fatalf("operational cause leaked publicly: %s", recorder.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	var records []supportreport.Record
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records = append(records[:0], store.records...)
		store.mu.Unlock()
		if len(records) != 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if len(records) != 1 {
		t.Fatalf("captured %d support records, want one", len(records))
	}
	record := records[0]
	if record.Cause != "system_error" || record.Errno != int(syscall.EIO) || record.HTTPStatus != http.StatusInternalServerError || record.Reference != reference || record.Outcome != "failed" {
		t.Fatalf("final owner lost mixed cause or request identity: %+v", record)
	}
}

func TestTunnelLeaseCreateExplainsSelfhostDomainRequirement(t *testing.T) {
	service := &fakeTunnelLeaseAPI{err: tunnelstore.ErrSelfhostLeaseDomainRequired}
	request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", `{"origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground"}}`)
	request.Header.Set("Idempotency-Key", "tunnel-domain-required")
	recorder := httptest.NewRecorder()
	tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"tunnel_domain_required"`) || !strings.Contains(body, `"retryable":false`) || !strings.Contains(body, `"outcome":"unchanged"`) || !strings.Contains(body, `"repair_action":"configure_tunnel_domain_or_pool"`) {
		t.Fatalf("domain requirement response = %d %s", recorder.Code, body)
	}
}

func TestLeaseCreateRequiresPublicOwnerSessionKind(t *testing.T) {
	for _, kind := range []string{"", "unknown", "lazy_runtime"} {
		service := &fakeTunnelLeaseAPI{}
		body := `{"origin":{"scheme":"http","address":"127.0.0.1:3000"},"lease":{"owner_machine_id":"machine_1","owner_session_id":"session_1"}}`
		if kind != "" {
			body = strings.Replace(body, `"owner_session_id":`, `"owner_session_kind":"`+kind+`","owner_session_id":`, 1)
		}
		request := tunnelLeaseHandlerRequest(http.MethodPost, "/v1/tunnels", body)
		request.Header.Set("Idempotency-Key", "create-kind")
		recorder := httptest.NewRecorder()
		tunnelLeaseCreate(service, nil).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest || service.createRequest.OwnerMachineID != "" {
			t.Fatalf("kind %q status=%d create=%+v", kind, recorder.Code, service.createRequest)
		}
	}
}
