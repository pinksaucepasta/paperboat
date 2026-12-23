package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/controlplane"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/previewdispatch"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelapi"
	"github.com/pinksaucepasta/paperboat/server/internal/previewtunnelstore"
	"github.com/pinksaucepasta/paperboat/server/internal/previewv1"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

type fakePreviewLeaseAPI struct {
	create        previewv1.CreateResult
	get           previewv1.PreviewResult
	list          previewv1.PreviewPage
	renew         previewv1.RenewResult
	stop          previewv1.StopResult
	err           error
	createRequest previewv1.CreateRequest
	mutation      previewv1.MutationRequest
	listCalls     int
	accessMode    string
}

func (f *fakePreviewLeaseAPI) SetAccess(_ context.Context, _ previewtunnelapi.RequestContext, _, mode string) (previewv1.PreviewResult, error) {
	f.accessMode = mode
	return f.get, f.err
}

func (f *fakePreviewLeaseAPI) Create(_ context.Context, _ previewtunnelapi.RequestContext, request previewv1.CreateRequest) (previewv1.CreateResult, error) {
	f.createRequest = request
	return f.create, f.err
}

func (f *fakePreviewLeaseAPI) Get(context.Context, previewtunnelapi.RequestContext, string) (previewv1.PreviewResult, error) {
	return f.get, f.err
}

func (f *fakePreviewLeaseAPI) List(context.Context, previewtunnelapi.RequestContext, string, int) (previewv1.PreviewPage, error) {
	f.listCalls++
	return f.list, f.err
}

func (f *fakePreviewLeaseAPI) CursorAfter(context.Context, previewtunnelapi.RequestContext, time.Time, string) (string, error) {
	return "", f.err
}

func (f *fakePreviewLeaseAPI) Renew(_ context.Context, _ previewtunnelapi.RequestContext, _ string, mutation previewv1.MutationRequest) (previewv1.RenewResult, error) {
	f.mutation = mutation
	return f.renew, f.err
}

func (f *fakePreviewLeaseAPI) Stop(_ context.Context, _ previewtunnelapi.RequestContext, _ string, mutation previewv1.MutationRequest) (previewv1.StopResult, error) {
	f.mutation = mutation
	return f.stop, f.err
}

type fakePreviewReadinessAPI struct {
	result                                                            previewv1.PreviewResult
	err                                                               error
	called                                                            bool
	request                                                           previewtunnelapi.RequestContext
	previewID, operationID, ownerMachineID, ownerSessionID, leaseETag string
	expectedGeneration                                                int64
	allocationState, edgeState, originState                           string
}

func (f *fakePreviewReadinessAPI) ObserveMachineReadiness(_ context.Context, request previewtunnelapi.RequestContext, previewID, operationID, ownerMachineID, ownerSessionID, leaseETag string, expectedGeneration int64, allocationState, edgeState, originState string) (previewv1.PreviewResult, error) {
	f.called = true
	f.request = request
	f.previewID, f.operationID, f.ownerMachineID, f.ownerSessionID, f.leaseETag = previewID, operationID, ownerMachineID, ownerSessionID, leaseETag
	f.expectedGeneration = expectedGeneration
	f.allocationState, f.edgeState, f.originState = allocationState, edgeState, originState
	return f.result, f.err
}

type fakePreviewMachineVerifier struct {
	claims       controlplane.MachineRequestClaims
	err          error
	method, path string
	body         []byte
}

func (f *fakePreviewMachineVerifier) VerifyMachineRequest(_ context.Context, _ string, _ []byte, method, path string, body []byte) (controlplane.MachineRequestClaims, error) {
	f.method, f.path, f.body = method, path, append([]byte(nil), body...)
	if f.err != nil {
		return controlplane.MachineRequestClaims{}, f.err
	}
	return f.claims, nil
}

func previewLeaseHandlerRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	request.SetPathValue("preview_id", "prv_1")
	ctx := context.WithValue(request.Context(), authContextKey{}, principal{
		User:   auth.User{ID: "acct_1", Role: auth.Role("user")},
		Client: &auth.ClientPrincipal{SessionID: "machine_1", Scopes: []string{"previews:read", "previews:write"}},
	})
	ctx = serverdiagnostics.WithRequestID(ctx, "req_1")
	ctx = serverdiagnostics.WithCorrelationID(ctx, "cor_1")
	return request.WithContext(ctx)
}

func previewReadinessHandlerRequest(body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/v1/previews/prv_1/readiness", strings.NewReader(body))
	request.SetPathValue("preview_id", "prv_1")
	request.Header.Set("Authorization", "Bearer machine-identity")
	request.Header.Set("X-Paperboat-Machine-Identity", "machine-identity")
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
	request.Header.Set("Idempotency-Key", "op_1")
	request.Header.Set("If-Match", previewtunnelapi.ETag(previewv1.Kind, "prv_1", 1))
	ctx := serverdiagnostics.WithRequestID(request.Context(), "req_1")
	ctx = serverdiagnostics.WithCorrelationID(ctx, "cor_1")
	return request.WithContext(ctx)
}

func validPreviewMachineVerifier() *fakePreviewMachineVerifier {
	return &fakePreviewMachineVerifier{claims: controlplane.MachineRequestClaims{
		UserID: "acct_1", MachineID: "machine_1", InstallationGeneration: 1, OperationID: "op_1",
	}}
}

func TestPreviewLeaseCreateHandlerReturnsCanonicalOperationForPendingWork(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	service := &fakePreviewLeaseAPI{create: previewv1.CreateResult{
		Preview:   previewv1.Preview{Schema: previewv1.Schema, Kind: previewv1.Kind, ID: "prv_1", AccountID: "acct_1", ActorID: "user_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: previewv1.Target{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Persistent: false, Endpoint: "https://abc.preview.example.test", LeaseDeadline: now.Add(time.Hour), State: "allocating", AllocationState: "pending", EdgeState: "pending", OriginState: "unknown", CreatedAt: now, LastRenewedAt: now},
		Operation: previewtunnelapi.Operation{Schema: previewv1.Schema, Kind: "operation", ID: "op_1", ResourceKind: "preview_lease", ResourceID: "prv_1", Phase: "connecting", State: "running", Progress: 60, CorrelationID: "cor_1", CreatedAt: now, UpdatedAt: now}, ETag: `"ptv1:preview_lease:prHZMQ:1"`,
	}}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground","target":{"scheme":"http","address":"127.0.0.1:3000"},"domains":[]}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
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
	if envelope.Data["kind"] != "operation" || envelope.Data["resource_kind"] != "preview_lease" || envelope.Data["preview"] != nil {
		t.Fatalf("non-canonical pending response = %#v", envelope.Data)
	}
	if service.createRequest.AccessMode != "" || service.createRequest.RequestHash == ([32]byte{}) {
		t.Fatalf("request normalization/hash = %#v", service.createRequest)
	}
}

func TestPreviewLeaseCreateHandlerRequiresExplicitDomainsArray(t *testing.T) {
	service := &fakePreviewLeaseAPI{}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground","target":{"scheme":"http","address":"127.0.0.1:3000"}}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if service.createRequest.OwnerMachineID != "" {
		t.Fatal("service was called without the canonical domains array")
	}
}

// File previews come only from sharing an Inbox file, which checks the file's size.
func TestPreviewLeaseCreateHandlerRefusesFileTargets(t *testing.T) {
	service := &fakePreviewLeaseAPI{}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground","target":{"scheme":"file","address":"0123456789abcdef"},"domains":[]}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || service.createRequest.OwnerMachineID != "" {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestPreviewLeaseCreateHandlerReturnsOperationHeaderForReadyReplay(t *testing.T) {
	now := time.Date(2026, 8, 30, 12, 0, 0, 0, time.UTC)
	service := &fakePreviewLeaseAPI{create: previewv1.CreateResult{
		Preview:   previewv1.Preview{Schema: previewv1.Schema, Kind: previewv1.Kind, ID: "prv_1", AccountID: "acct_1", ActorID: "user_1", OwnerMachineID: "machine_1", OwnerSessionID: "session_1", OwnerSessionKind: "foreground", Target: previewv1.Target{Scheme: "http", Address: "127.0.0.1:3000"}, AccessMode: "public", Persistent: false, Endpoint: "https://abc.preview.example.test", LeaseDeadline: now.Add(time.Hour), State: "ready", AllocationState: "ready", EdgeState: "ready", OriginState: "ready", CreatedAt: now, LastRenewedAt: now},
		Operation: previewtunnelapi.Operation{Schema: previewv1.Schema, Kind: "operation", ID: "op_1", ResourceKind: "preview_lease", ResourceID: "prv_1", Phase: "ready", State: "succeeded", Progress: 100, CorrelationID: "cor_1", CreatedAt: now, UpdatedAt: now}, ETag: `"ptv1:preview_lease:prHZMQ:2"`,
	}}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground","target":{"scheme":"http","address":"127.0.0.1:3000"},"domains":[]}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("X-Paperboat-Operation-ID") != "op_1" {
		t.Fatalf("operation header = %q", recorder.Header().Get("X-Paperboat-Operation-ID"))
	}
	if strings.Contains(recorder.Body.String(), `"operation_id"`) {
		t.Fatal("ready preview response leaked operation_id into the resource")
	}
}

func TestPreviewLeaseReadinessRequiresMachineProofAndBindsOwner(t *testing.T) {
	body := `{"owner_machine_id":"machine_1","owner_session_id":"session_1","allocation_state":"ready","edge_state":"ready","origin_state":"ready"}`
	service := &fakePreviewReadinessAPI{result: previewv1.PreviewResult{Preview: previewv1.Preview{ID: "prv_1", State: "ready"}, ETag: previewtunnelapi.ETag(previewv1.Kind, "prv_1", 2)}}
	verifier := validPreviewMachineVerifier()
	recorder := httptest.NewRecorder()
	previewLeaseReadiness(service, verifier).ServeHTTP(recorder, previewReadinessHandlerRequest(body))
	if recorder.Code != http.StatusOK || !service.called {
		t.Fatalf("valid readiness status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
	}
	if service.request.Actor.AccountID != "acct_1" || service.request.Actor.ActorID != "acct_1" || service.request.Actor.MachineID != "machine_1" || service.request.Actor.HostID != "machine_1" {
		t.Fatalf("readiness actor = %#v", service.request.Actor)
	}
	if service.previewID != "prv_1" || service.operationID != "op_1" || service.ownerMachineID != "machine_1" || service.ownerSessionID != "session_1" || service.expectedGeneration != 1 || service.leaseETag != previewtunnelapi.ETag(previewv1.Kind, "prv_1", 1) {
		t.Fatalf("readiness binding = preview=%q operation=%q machine=%q session=%q generation=%d etag=%q", service.previewID, service.operationID, service.ownerMachineID, service.ownerSessionID, service.expectedGeneration, service.leaseETag)
	}
	if verifier.method != http.MethodPost || verifier.path != "/v1/previews/prv_1/readiness" || string(verifier.body) != body {
		t.Fatalf("proof binding = method=%q path=%q body=%q", verifier.method, verifier.path, verifier.body)
	}
}

func TestPreviewLeaseReadinessRejectsBrowserAndMachineBindingMismatches(t *testing.T) {
	body := `{"owner_machine_id":"machine_1","owner_session_id":"session_1","allocation_state":"ready","edge_state":"ready","origin_state":"ready"}`
	t.Run("browser", func(t *testing.T) {
		service := &fakePreviewReadinessAPI{}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/previews/prv_1/readiness", strings.NewReader(body))
		request.SetPathValue("preview_id", "prv_1")
		request.Header.Set("Idempotency-Key", "op_1")
		request.Header.Set("If-Match", previewtunnelapi.ETag(previewv1.Kind, "prv_1", 1))
		previewLeaseReadiness(service, validPreviewMachineVerifier()).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized || service.called {
			t.Fatalf("browser status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
		}
	})
	t.Run("different machine in same account", func(t *testing.T) {
		service := &fakePreviewReadinessAPI{}
		verifier := validPreviewMachineVerifier()
		verifier.claims.MachineID = "machine_2"
		recorder := httptest.NewRecorder()
		previewLeaseReadiness(service, verifier).ServeHTTP(recorder, previewReadinessHandlerRequest(body))
		if recorder.Code != http.StatusForbidden || service.called {
			t.Fatalf("machine mismatch status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
		}
	})
	t.Run("wrong proof or body", func(t *testing.T) {
		service := &fakePreviewReadinessAPI{}
		verifier := validPreviewMachineVerifier()
		verifier.err = controlplane.ErrHelperProof
		recorder := httptest.NewRecorder()
		previewLeaseReadiness(service, verifier).ServeHTTP(recorder, previewReadinessHandlerRequest(body))
		if recorder.Code != http.StatusUnauthorized || service.called {
			t.Fatalf("proof mismatch status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
		}
	})
	t.Run("proof verifier outage", func(t *testing.T) {
		service := &fakePreviewReadinessAPI{}
		verifier := validPreviewMachineVerifier()
		verifier.err = syscall.ECONNRESET
		recorder := httptest.NewRecorder()
		previewLeaseReadiness(service, verifier).ServeHTTP(recorder, previewReadinessHandlerRequest(body))
		if recorder.Code != http.StatusServiceUnavailable || service.called || !strings.Contains(recorder.Body.String(), `"code":"authorization_unavailable"`) {
			t.Fatalf("verifier outage status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
		}
		if strings.Contains(recorder.Body.String(), "connection reset") {
			t.Fatalf("verifier outage leaked its private cause: %s", recorder.Body.String())
		}
	})
	t.Run("identity and bearer mismatch", func(t *testing.T) {
		service := &fakePreviewReadinessAPI{}
		request := previewReadinessHandlerRequest(body)
		request.Header.Set("Authorization", "Bearer another-machine-identity")
		recorder := httptest.NewRecorder()
		previewLeaseReadiness(service, validPreviewMachineVerifier()).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusUnauthorized || service.called {
			t.Fatalf("credential mismatch status=%d called=%v body=%s", recorder.Code, service.called, recorder.Body.String())
		}
	})
}

func TestPreviewLeaseReadinessMapsGenerationAndSessionFailures(t *testing.T) {
	body := `{"owner_machine_id":"machine_1","owner_session_id":"session_1","allocation_state":"ready","edge_state":"ready","origin_state":"ready"}`
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{name: "session", err: previewv1.ErrOwnerDenied, want: http.StatusForbidden},
		{name: "generation", err: previewtunnelstore.ErrGenerationConflict, want: http.StatusPreconditionFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := &fakePreviewReadinessAPI{err: test.err}
			recorder := httptest.NewRecorder()
			previewLeaseReadiness(service, validPreviewMachineVerifier()).ServeHTTP(recorder, previewReadinessHandlerRequest(body))
			if recorder.Code != test.want || !service.called {
				t.Fatalf("status=%d want=%d called=%v body=%s", recorder.Code, test.want, service.called, recorder.Body.String())
			}
		})
	}
}

// A requested vanity endpoint is not a field of the request: it is ignored, never honoured.
func TestPreviewLeaseCreateHandlerIgnoresVanityEndpoint(t *testing.T) {
	service := &fakePreviewLeaseAPI{}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","endpoint":"https://custom.preview.example.test","owner_session_kind":"foreground","target":{"scheme":"http","address":"127.0.0.1:3000"},"domains":[]}`)
	request.Header.Set("Idempotency-Key", "create_1")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusAccepted || strings.Contains(recorder.Body.String(), "custom.preview") {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if service.createRequest.OwnerMachineID != "machine_1" || strings.Contains(fmt.Sprintf("%+v", service.createRequest), "custom.preview") {
		t.Fatal("vanity endpoint reached the service")
	}
	for _, body := range []string{"null", `{} {}`} {
		service = &fakePreviewLeaseAPI{}
		request = previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", body)
		request.Header.Set("Idempotency-Key", "create_1")
		recorder = httptest.NewRecorder()
		previewLeaseCreate(service).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("body %q status = %d, body = %s", body, recorder.Code, recorder.Body.String())
		}
	}
}

func TestPreviewLeaseMutationHandlerParsesStrongETagAndIdempotency(t *testing.T) {
	service := &fakePreviewLeaseAPI{renew: previewv1.RenewResult{Preview: previewv1.Preview{ID: "prv_1"}, ETag: `"ptv1:preview_lease:prHZMQ:2"`}}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews/prv_1/lease/renew", `{}`)
	request.Header.Set("If-Match", `"ptv1:preview_lease: cHJ2XzE:1"`)
	request.Header.Set("Idempotency-Key", "renew_1")
	// The value above intentionally contains a space and must be rejected.
	recorder := httptest.NewRecorder()
	previewLeaseRenew(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || service.mutation.ExpectedGeneration != 0 {
		t.Fatalf("invalid ETag status=%d mutation=%#v", recorder.Code, service.mutation)
	}

	request = previewLeaseHandlerRequest(http.MethodPost, "/v1/previews/prv_1/lease/renew", `{"owner_session_id":"session_1"}`)
	request.Header.Set("If-Match", `"ptv1:preview_lease:cHJ2XzE:1"`)
	request.Header.Set("Idempotency-Key", "renew_1")
	recorder = httptest.NewRecorder()
	previewLeaseRenew(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || service.mutation.ExpectedGeneration != 1 || service.mutation.OwnerSessionID != "session_1" || recorder.Header().Get("ETag") == "" {
		t.Fatalf("valid ETag status=%d mutation=%#v body=%s", recorder.Code, service.mutation, recorder.Body.String())
	}
}

func machinePreviewMutationRequest(method, target, body string) *http.Request {
	request := previewLeaseHandlerRequest(method, target, body)
	request.Header.Set("Authorization", "Bearer machine-identity")
	request.Header.Set("X-Paperboat-Machine-Identity", "machine-identity")
	request.Header.Set("X-Paperboat-Machine-Proof", base64.RawURLEncoding.EncodeToString([]byte("proof")))
	request.Header.Set("If-Match", `"ptv1:preview_lease:cHJ2XzE:1"`)
	request.Header.Set("Idempotency-Key", "op_1")
	return request
}

func TestPreviewLeaseRenewAndStopAcceptMachineProof(t *testing.T) {
	service := &fakePreviewLeaseAPI{
		renew: previewv1.RenewResult{Preview: previewv1.Preview{ID: "prv_1"}, ETag: `"ptv1:preview_lease:cHJ2XzE:2"`},
		stop:  previewv1.StopResult{Preview: previewv1.Preview{ID: "prv_1"}, ETag: `"ptv1:preview_lease:cHJ2XzE:2"`},
	}
	verifier := validPreviewMachineVerifier()

	renewRequest := machinePreviewMutationRequest(http.MethodPost, "/v1/previews/prv_1/lease/renew", `{"owner_session_id":"session_1"}`)
	renewResponse := httptest.NewRecorder()
	previewLeaseRenew(service, verifier).ServeHTTP(renewResponse, renewRequest)
	if renewResponse.Code != http.StatusOK {
		t.Fatalf("machine renew status = %d, body = %s", renewResponse.Code, renewResponse.Body.String())
	}
	if verifier.method != http.MethodPost || verifier.path != "/v1/previews/prv_1/lease/renew" || string(verifier.body) != `{"owner_session_id":"session_1"}` {
		t.Fatalf("machine renew proof binding = method %q path %q body %q", verifier.method, verifier.path, verifier.body)
	}
	if service.mutation.ExpectedGeneration != 1 || service.mutation.OwnerSessionID != "session_1" {
		t.Fatalf("machine renew mutation = %#v", service.mutation)
	}

	verifier.method, verifier.path, verifier.body = "", "", nil
	stopRequest := machinePreviewMutationRequest(http.MethodDelete, "/v1/previews/prv_1", "")
	stopResponse := httptest.NewRecorder()
	previewLeaseStop(service, verifier).ServeHTTP(stopResponse, stopRequest)
	if stopResponse.Code != http.StatusOK {
		t.Fatalf("machine stop status = %d, body = %s", stopResponse.Code, stopResponse.Body.String())
	}
	if verifier.method != http.MethodDelete || verifier.path != "/v1/previews/prv_1" || len(verifier.body) != 0 {
		t.Fatalf("machine stop proof binding = method %q path %q body %q", verifier.method, verifier.path, verifier.body)
	}
}

func TestPreviewLeaseMachineMutationRejectsInvalidProofBeforeService(t *testing.T) {
	for _, test := range []struct {
		name    string
		method  string
		handler func(*fakePreviewLeaseAPI, machineRequestVerifier) http.Handler
		target  string
		body    string
	}{
		{name: "renew", method: http.MethodPost, handler: func(service *fakePreviewLeaseAPI, verifier machineRequestVerifier) http.Handler {
			return previewLeaseRenew(service, verifier)
		}, target: "/v1/previews/prv_1/lease/renew", body: `{"owner_session_id":"session_1"}`},
		{name: "stop", method: http.MethodDelete, handler: func(service *fakePreviewLeaseAPI, verifier machineRequestVerifier) http.Handler {
			return previewLeaseStop(service, verifier)
		}, target: "/v1/previews/prv_1", body: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, invalid := range []struct {
				name     string
				mutate   func(*http.Request)
				verifier *fakePreviewMachineVerifier
			}{
				{name: "malformed", mutate: func(request *http.Request) {
					request.Header.Set("X-Paperboat-Machine-Proof", "not-base64")
				}, verifier: validPreviewMachineVerifier()},
				{name: "wrong-operation", mutate: func(*http.Request) {}, verifier: &fakePreviewMachineVerifier{claims: controlplane.MachineRequestClaims{
					UserID: "acct_1", MachineID: "machine_1", InstallationGeneration: 1, OperationID: "other-operation",
				}}},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					service := &fakePreviewLeaseAPI{}
					request := machinePreviewMutationRequest(test.method, test.target, test.body)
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

func TestPreviewLeaseMutationAuthBypassesClientAuthForMachineProof(t *testing.T) {
	called := false
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})
	request := httptest.NewRequest(http.MethodDelete, "/v1/previews/prv_1", strings.NewReader("{}"))
	request.Header.Set("X-Paperboat-Machine-Identity", "machine-identity")
	request.Header.Set("X-Paperboat-Machine-Proof", "proof")
	recorder := httptest.NewRecorder()
	previewLeaseMutationAuth(nil, nil, nil, next).ServeHTTP(recorder, request)
	if !called || recorder.Code != http.StatusNoContent {
		t.Fatalf("machine mutation wrapper status=%d called=%v", recorder.Code, called)
	}
}

func TestPreviewLeaseStopEmptyAndObjectBodiesShareRequestHash(t *testing.T) {
	service := &fakePreviewLeaseAPI{stop: previewv1.StopResult{Preview: previewv1.Preview{ID: "prv_1"}, ETag: `"ptv1:preview_lease:cHJ2XzE:2"`}}
	newRequest := func(body string) *http.Request {
		request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews/prv_1/lease/stop", body)
		request.Header.Set("If-Match", `"ptv1:preview_lease:cHJ2XzE:1"`)
		request.Header.Set("Idempotency-Key", "stop_1")
		return request
	}
	first := httptest.NewRecorder()
	previewLeaseStop(service).ServeHTTP(first, newRequest(""))
	if first.Code != http.StatusOK {
		t.Fatalf("empty stop status = %d, body = %s", first.Code, first.Body.String())
	}
	firstHash := service.mutation.RequestHash
	second := httptest.NewRecorder()
	previewLeaseStop(service).ServeHTTP(second, newRequest("{}"))
	if second.Code != http.StatusOK {
		t.Fatalf("object stop status = %d, body = %s", second.Code, second.Body.String())
	}
	if service.mutation.RequestHash != firstHash || firstHash == ([32]byte{}) {
		t.Fatalf("empty and object stop hashes differ: first=%x second=%x", firstHash, service.mutation.RequestHash)
	}
}

func TestPreviewLeaseListMapsInvalidCursorSeparatelyFromPrecondition(t *testing.T) {
	service := &fakePreviewLeaseAPI{err: previewtunnelapi.ErrInvalidCursor}
	request := previewLeaseHandlerRequest(http.MethodGet, "/v1/previews?cursor=bad", "")
	recorder := httptest.NewRecorder()
	previewLeaseList(service).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"code":"invalid_cursor"`) || !strings.Contains(recorder.Body.String(), `"repair_action":"restart_pagination"`) {
		t.Fatalf("invalid cursor response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestPreviewLeaseReadinessMapsAttachmentGateAsRetryable(t *testing.T) {
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews/prv_1/readiness", "{}")
	recorder := httptest.NewRecorder()
	writePreviewLeaseError(recorder, request, previewv1.ErrAttachmentNotReady)
	if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), `"code":"preview_attachment_not_ready"`) || !strings.Contains(recorder.Body.String(), `"retryable":true`) || !strings.Contains(recorder.Body.String(), `"repair_action":"retry_readiness"`) {
		t.Fatalf("attachment readiness response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func TestPreviewLeasePureOwnerDenialRemainsForbidden(t *testing.T) {
	request := previewLeaseHandlerRequest(http.MethodGet, "/v1/previews/prv_1", "")
	recorder := httptest.NewRecorder()
	writePreviewLeaseError(recorder, request, previewtunnelstore.ErrOwnerNotFound)
	var response ErrorResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusForbidden || response.Error.Code != "forbidden" || response.Error.Outcome != "unchanged" {
		t.Fatalf("pure owner denial = %d %+v", recorder.Code, response.Error)
	}
}

func TestPreviewLeaseMixedOwnerDenialAndOperationalCauseStaysUnavailable(t *testing.T) {
	store := &supportTestStore{}
	reports, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = reports.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews/prv_1/readiness", "{}")
	reference := supportreport.NewReference()
	request.Header.Set("Support-Reference", reference)
	recorder := httptest.NewRecorder()
	cause := syscall.EIO
	mixedErr := errors.Join(previewtunnelstore.ErrOwnerNotFound, cause)
	handler := supportMiddleware(reports, slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writePreviewLeaseError(w, r, mixedErr)
	}))
	handler.ServeHTTP(recorder, request)
	var response ErrorResponse
	if decodeErr := json.Unmarshal(recorder.Body.Bytes(), &response); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if recorder.Code != http.StatusServiceUnavailable || response.Error.Code != "control_unavailable" || response.Error.Outcome != "uncertain" || response.Error.Retryable == nil || !*response.Error.Retryable || response.Error.RepairAction != "retry" {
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
	if record.Cause != "system_error" || record.Errno != int(syscall.EIO) || record.HTTPStatus != http.StatusServiceUnavailable || record.Reference != reference || record.Outcome != "failed" {
		t.Fatalf("final owner lost mixed cause or request identity: %+v", record)
	}
}

// A dispatch timeout keeps its own code even when storing the uncertain outcome failed too.
func TestPreviewLeaseUnrecordedDispatchTimeoutKeepsItsCode(t *testing.T) {
	dispatch := &previewdispatch.DispatchError{Code: "timeout", Uncertain: true, Retryable: true, Cause: context.DeadlineExceeded}
	for name, err := range map[string]error{
		"direct":     &previewv1.DispatchRecordError{Dispatch: dispatch, Record: context.DeadlineExceeded},
		"wrapped":    fmt.Errorf("create: %w", &previewv1.DispatchRecordError{Dispatch: dispatch, Record: syscall.EIO}),
		"dispatched": fmt.Errorf("create: %w", dispatch),
	} {
		recorder := httptest.NewRecorder()
		writePreviewLeaseError(recorder, previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", "{}"), err)
		var response ErrorResponse
		if decodeErr := json.Unmarshal(recorder.Body.Bytes(), &response); decodeErr != nil {
			t.Fatal(decodeErr)
		}
		if recorder.Code != http.StatusServiceUnavailable || response.Error.Code != "timeout" || response.Error.RepairAction != "inspect_operation" {
			t.Fatalf("%s: %d %+v", name, recorder.Code, response.Error)
		}
	}
	if directPreviewDispatchError(errors.Join(dispatch, syscall.EIO)) != nil {
		t.Fatal("an arbitrary joined failure was classified as the dispatch failure")
	}
}

func TestPreviewLeaseCreateProjectsDispatchFailureWithRecoveryGuidance(t *testing.T) {
	t.Run("uncertain response read reuses operation key", func(t *testing.T) {
		cause := fmt.Errorf("remote URL SECRET_REMOTE: %w", syscall.ECONNRESET)
		request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", "{}")
		request.Header.Set("Idempotency-Key", "create_existing")
		recorder := httptest.NewRecorder()
		writePreviewLeaseError(recorder, request, &previewdispatch.DispatchError{Code: "remote_response_read_failed", Uncertain: true, Retryable: true, Cause: cause})
		var envelope struct {
			Error struct {
				Code         string `json:"code"`
				Message      string `json:"message"`
				Outcome      string `json:"outcome"`
				Retryable    bool   `json:"retryable"`
				RepairAction string `json:"repair_action"`
			} `json:"error"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusServiceUnavailable || envelope.Error.Code != "remote_response_read_failed" || envelope.Error.Outcome != "uncertain" || !envelope.Error.Retryable || envelope.Error.RepairAction != "inspect_operation" || !strings.Contains(envelope.Error.Message, "same Idempotency-Key") || strings.Contains(recorder.Body.String(), "SECRET_REMOTE") || strings.Contains(recorder.Body.String(), "connection reset") {
			t.Fatalf("uncertain dispatch response = %d %+v %s", recorder.Code, envelope.Error, recorder.Body.String())
		}
	})

	t.Run("explicit remote rejection creates failed attempt", func(t *testing.T) {
		request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", "{}")
		recorder := httptest.NewRecorder()
		writePreviewLeaseError(recorder, request, &previewdispatch.DispatchError{Code: "remote_rejected", Cause: errors.New("machine response SECRET_RESPONSE")})
		var envelope struct {
			Error struct {
				Code         string `json:"code"`
				Message      string `json:"message"`
				Outcome      string `json:"outcome"`
				Retryable    bool   `json:"retryable"`
				RepairAction string `json:"repair_action"`
			} `json:"error"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if recorder.Code != http.StatusBadGateway || envelope.Error.Code != "remote_rejected" || envelope.Error.Outcome != "changed" || envelope.Error.Retryable || envelope.Error.RepairAction != "check_machine" || strings.Contains(recorder.Body.String(), "SECRET_RESPONSE") {
			t.Fatalf("rejected dispatch response = %d %+v %s", recorder.Code, envelope.Error, recorder.Body.String())
		}
	})

	t.Run("unknown dispatch code is not reflected", func(t *testing.T) {
		request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", "{}")
		recorder := httptest.NewRecorder()
		writePreviewLeaseError(recorder, request, &previewdispatch.DispatchError{Code: "secret_dynamic_code"})
		if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), `"code":"internal_error"`) || strings.Contains(recorder.Body.String(), "secret_dynamic_code") {
			t.Fatalf("unknown dispatch response = %d %s", recorder.Code, recorder.Body.String())
		}
	})
}

func TestPreviewLeaseCreateExplainsSelfhostDomainRequirement(t *testing.T) {
	service := &fakePreviewLeaseAPI{err: previewtunnelstore.ErrSelfhostPreviewDomainRequired}
	request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", `{"owner_machine_id":"machine_1","owner_session_id":"session_1","owner_session_kind":"foreground","target":{"scheme":"http","address":"127.0.0.1:3000"},"domains":[]}`)
	request.Header.Set("Idempotency-Key", "preview-domain-required")
	recorder := httptest.NewRecorder()
	previewLeaseCreate(service).ServeHTTP(recorder, request)
	body := recorder.Body.String()
	if recorder.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"preview_domain_required"`) || !strings.Contains(body, `"retryable":false`) || !strings.Contains(body, `"outcome":"unchanged"`) || !strings.Contains(body, `"repair_action":"configure_preview_domain_or_pool"`) {
		t.Fatalf("domain requirement response = %d %s", recorder.Code, body)
	}
}

func TestPreviewCreateRequiresPublicOwnerSessionKind(t *testing.T) {
	for _, kind := range []string{"", "unknown", "lazy_runtime"} {
		service := &fakePreviewLeaseAPI{}
		body := `{"owner_machine_id":"machine_1","owner_session_id":"session_1","target":{"scheme":"http","address":"127.0.0.1:3000"},"domains":[]}`
		if kind != "" {
			body = strings.Replace(body, `"target":`, `"owner_session_kind":"`+kind+`","target":`, 1)
		}
		request := previewLeaseHandlerRequest(http.MethodPost, "/v1/previews", body)
		request.Header.Set("Idempotency-Key", "create-kind")
		recorder := httptest.NewRecorder()
		previewLeaseCreate(service).ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest || service.createRequest.OwnerMachineID != "" {
			t.Fatalf("kind %q status=%d create=%+v", kind, recorder.Code, service.createRequest)
		}
	}
}

// support_50a7f460: a create that reached no machine because no edge could take it yet (an edge restart)
// or the machine was offline is a state the caller retries, answered 409, never a 5xx.
func TestPreviewDispatchUnreachedMachineIsNotAServerError(t *testing.T) {
	for code, retryAfter := range map[string]string{"machine_route_moving": "2", "machine_unavailable": "", "machine_unreachable": "2"} {
		dispatch := &previewdispatch.DispatchError{Code: code, Retryable: true, Cause: previewdispatch.ErrRouteUnavailable}
		w := httptest.NewRecorder()
		writePreviewDispatchError(w, httptest.NewRequest(http.MethodPost, "/v1/previews", nil), dispatch, dispatch)
		if w.Code != http.StatusConflict || w.Header().Get("Retry-After") != retryAfter || !strings.Contains(w.Body.String(), `"`+code+`"`) {
			t.Fatalf("%s: status=%d Retry-After=%q body=%s", code, w.Code, w.Header().Get("Retry-After"), w.Body.String())
		}
		if code == "machine_unreachable" && !strings.Contains(w.Body.String(), "the machine or its edge could not be reached") {
			t.Fatalf("machine_unreachable message: %s", w.Body.String())
		}
	}
}

// L41: a 409 machine_unreachable is still logged (warn) with its cause chain
// and target host, so a broken edge ingress or TLS config is not silent.
func TestPreviewDispatchUnreachableIsLoggedAtWarn(t *testing.T) {
	request, logs, _ := diagnosticRequest("/v1/previews")
	cause := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	dispatch := &previewdispatch.DispatchError{Code: "machine_unreachable", Retryable: true, Cause: cause, TargetHost: "machine-1.rt.example.test"}
	w := httptest.NewRecorder()
	writePreviewDispatchError(w, request, dispatch, dispatch)
	out := logs.String()
	if w.Code != http.StatusConflict || !strings.Contains(out, `"level":"WARN"`) || !strings.Contains(out, "machine-1.rt.example.test") || !strings.Contains(out, "OpError") {
		t.Fatalf("status=%d logs=%s", w.Code, out)
	}
	if strings.Contains(out, "Bearer") {
		t.Fatalf("log leaked a credential: %s", out)
	}
}
