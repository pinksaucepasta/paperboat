package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/telemetry"
)

type supportTestStore struct {
	mu      sync.Mutex
	records []supportreport.Record
	fail    bool
	looked  bool
}

func (s *supportTestStore) Save(_ context.Context, r supportreport.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, r)
	return nil
}
func (s *supportTestStore) Lookup(_ context.Context, actor, owner, ref string, operator bool) ([]supportreport.Record, error) {
	s.looked = true
	if s.fail {
		return nil, errors.New("audit unavailable")
	}
	return []supportreport.Record{{Reference: ref, OwnerID: owner, Code: "internal_error", EventID: "01234567890123456789012345678901"}}, nil
}
func (s *supportTestStore) Cleanup(context.Context) error { return nil }
func TestSupportLookupAuthorityAndDisclosure(t *testing.T) {
	ref := supportreport.NewReference()
	for _, role := range []auth.Role{auth.Role("user"), auth.RoleSupport, auth.RoleAdmin} {
		store := &supportTestStore{}
		service, _ := supportreport.New(store, supportreport.Config{})
		req := httptest.NewRequest("GET", "/v1/admin/support/"+ref+"?owner_id=usr_target", nil)
		req.SetPathValue("reference", ref)
		req.Pattern = "GET /v1/admin/support/{reference}"
		req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_operator", Role: role}, Session: auth.Session{OperatorAuthenticatedAt: time.Now()}}))
		rr := httptest.NewRecorder()
		operatorGuard(&operatorAuditFake{}, supportLookup(service, nil, true, "https://sentry.example/issues/")).ServeHTTP(rr, req)
		if role == auth.Role("user") {
			if rr.Code != 403 || store.looked {
				t.Fatal("nonoperator accessed evidence")
			}
			continue
		}
		if rr.Code != 200 || !store.looked || !strings.Contains(rr.Body.String(), "sentry.example") {
			t.Fatalf("operator lookup: %d %s", rr.Code, rr.Body.String())
		}
		store.fail = true
		rr = httptest.NewRecorder()
		operatorGuard(&operatorAuditFake{}, supportLookup(service, nil, true, "")).ServeHTTP(rr, req)
		if rr.Code != 503 || strings.Contains(rr.Body.String(), "012345678901") {
			t.Fatal("audit failure disclosed evidence")
		}
	}
	store := &supportTestStore{}
	service, _ := supportreport.New(store, supportreport.Config{})
	req := httptest.NewRequest("GET", "/v1/support/"+ref, nil)
	req.SetPathValue("reference", ref)
	req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_owner"}}))
	rr := httptest.NewRecorder()
	supportLookup(service, nil, false, "").ServeHTTP(rr, req)
	if rr.Code != 200 || strings.Contains(rr.Body.String(), "sentry") || strings.Contains(rr.Body.String(), "internal_error") || strings.Contains(rr.Body.String(), "usr_owner") {
		t.Fatal("self lookup leaked internal evidence")
	}
}
func TestSupportReferenceAndPanicCapture(t *testing.T) {
	store := &supportTestStore{}
	service, _ := supportreport.New(store, supportreport.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { service.Run(ctx); close(done) }()
	defer func() {
		cancel()
		<-done
		store.mu.Lock()
		defer store.mu.Unlock()
		if len(store.records) != 1 {
			t.Errorf("panic reported %d times", len(store.records))
		}
	}()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := supportMiddleware(service, logger, timeout(time.Second, logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { bindSupportOwner(r.Context(), "usr_a"); panic("SECRET") })))
	ref := supportreport.NewReference()
	r := httptest.NewRequest("GET", "/secret/path?token=SECRET", nil)
	r.Header.Set("Support-Reference", ref)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 500 || w.Header().Get("Support-Reference") != ref || !strings.Contains(w.Body.String(), ref) || strings.Contains(w.Body.String(), "SECRET") {
		t.Fatalf("invalid error response: %s", w.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		n := len(store.records)
		if n > 0 {
			first := store.records[0]
			store.mu.Unlock()
			if first.Code != "panic" || first.OwnerID != "usr_a" {
				t.Fatalf("initiating failure lost: %+v", first)
			}
			return
		}
		store.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	t.Fatal("failure was not captured")
}

func TestReadinessFailureRetainsUnderlyingCause(t *testing.T) {
	store := &supportTestStore{}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = service.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	router := NewRouter(Options{
		Config: config.Default(), SupportReports: service,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadinessChecker: readinessFunc(func(context.Context) error { return context.DeadlineExceeded }),
	})
	reference := supportreport.NewReference()
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/readyz", nil)
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Support-Reference", reference)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness status=%d body=%s", response.Code, response.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		if len(records) > 0 {
			fault := records[0]
			if fault.Cause != "deadline_exceeded" || fault.HTTPStatus != http.StatusServiceUnavailable || fault.Reference != reference {
				t.Fatalf("readiness cause/reference/status lost: %+v", fault)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("readiness failure was not reported")
}

func TestTimeoutPreservesDeadlineCauseAndIgnoresClientCancellation(t *testing.T) {
	store := &supportTestStore{}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancelReporter := context.WithCancel(context.Background())
	serviceDone := make(chan struct{})
	go func() { _ = service.Run(runCtx); close(serviceDone) }()
	defer func() { cancelReporter(); <-serviceDone }()

	deadlineRelease := make(chan struct{})
	deadlineStarted := make(chan struct{})
	deadlineHandlerDone := make(chan struct{})
	cancelRelease := make(chan struct{})
	cancelStarted := make(chan struct{})
	cancelHandlerDone := make(chan struct{})
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/deadline":
			close(deadlineStarted)
			<-deadlineRelease
			close(deadlineHandlerDone)
			w.WriteHeader(http.StatusNoContent)
		case "/cancel":
			close(cancelStarted)
			<-cancelRelease
			close(cancelHandlerDone)
			w.WriteHeader(http.StatusNoContent)
		}
	})
	cfg := config.Default()
	cfg.HTTP.RequestTimeout = 30 * time.Millisecond
	router := NewRouter(Options{Config: cfg, SupportReports: service, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), OverrideHandler: handler})

	deadlineResponse := httptest.NewRecorder()
	router.ServeHTTP(deadlineResponse, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/deadline", nil))
	if deadlineResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("deadline status=%d body=%s", deadlineResponse.Code, deadlineResponse.Body.String())
	}
	close(deadlineRelease)
	select {
	case <-deadlineStarted:
	case <-time.After(time.Second):
		t.Fatal("deadline handler did not start")
	}
	select {
	case <-deadlineHandlerDone:
	case <-time.After(time.Second):
		t.Fatal("deadline handler did not exit")
	}

	cancelCtx, cancelRequest := context.WithCancel(context.Background())
	cancelResponse := httptest.NewRecorder()
	cancelRequestDone := make(chan struct{})
	go func() {
		router.ServeHTTP(cancelResponse, httptest.NewRequestWithContext(cancelCtx, http.MethodGet, "http://127.0.0.1/cancel", nil))
		close(cancelRequestDone)
	}()
	select {
	case <-cancelStarted:
	case <-time.After(time.Second):
		t.Fatal("cancellation handler did not start")
	}
	cancelRequest()
	select {
	case <-cancelRequestDone:
	case <-time.After(time.Second):
		t.Fatal("canceled request did not return")
	}
	close(cancelRelease)
	select {
	case <-cancelHandlerDone:
	case <-time.After(time.Second):
		t.Fatal("canceled handler did not exit")
	}

	cancelReporter()
	select {
	case <-serviceDone:
	case <-time.After(time.Second):
		t.Fatal("support reporter did not drain")
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.records) != 1 {
		t.Fatalf("recorded %d failures, want only the server deadline", len(store.records))
	}
	if store.records[0].Cause != "deadline_exceeded" || store.records[0].HTTPStatus != http.StatusServiceUnavailable {
		t.Fatalf("deadline cause was not preserved: %+v", store.records[0])
	}
	if cancelResponse.Code == http.StatusServiceUnavailable {
		t.Fatalf("client cancellation returned synthetic failure: %s", cancelResponse.Body.String())
	}
}

func TestTelemetryDiagnosticsSerializationFailureRetainsCause(t *testing.T) {
	store := &supportTestStore{}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = service.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()

	diagnostics, err := telemetry.NewDiagnostics(telemetry.DiagnosticsConfig{Now: func() time.Time { return time.Unix(12, 0).UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	reference := supportreport.NewReference()
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/diagnostics", nil)
	request.RemoteAddr = "127.0.0.1:43210"
	request.Header.Set("Support-Reference", reference)
	response := httptest.NewRecorder()
	handler := supportMiddleware(service, slog.New(slog.NewTextHandler(io.Discard, nil)), telemetryDiagnostics(diagnostics))
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("diagnostics status=%d body=%s", response.Code, response.Body.String())
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		if len(records) > 0 {
			fault := records[0]
			errorChain := strings.Join(fault.ErrorChain, " ")
			if fault.Code != "diagnostics_unavailable" || fault.Cause != "service_unavailable" || !strings.Contains(" "+errorChain+" ", " Error ") || fault.HTTPStatus != http.StatusServiceUnavailable || fault.Reference != reference {
				t.Fatalf("diagnostics cause/reference/status lost: %+v", fault)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("diagnostics failure was not reported")
}

type noFaultSupportStore struct{ supportTestStore }

func (s *noFaultSupportStore) Lookup(context.Context, string, string, string, bool) ([]supportreport.Record, error) {
	return nil, nil
}

type uploadLookupFake struct {
	uploaded string
	err      error
	asked    string
}

func (f *uploadLookupFake) Find(_ context.Context, userID, _ string) (diagnosticuploads.Intent, error) {
	f.asked = userID
	if f.err == nil && f.uploaded == "" {
		return diagnosticuploads.Intent{}, diagnosticuploads.ErrNotFound
	}
	return diagnosticuploads.Intent{UserID: f.uploaded, State: "uploaded", Bytes: 42}, f.err
}

// F15-02: a reference printed by `pb bugreport` resolves for the person who uploaded it,
// although the upload is not a fault; a reference nobody uploaded stays unavailable.
func TestSupportLookupResolvesAnUploadedBugreportReference(t *testing.T) {
	ref := supportreport.NewReference()
	lookup := func(uploads supportUploadLookup) *httptest.ResponseRecorder {
		service, _ := supportreport.New(&noFaultSupportStore{}, supportreport.Config{})
		req := httptest.NewRequest("GET", "/v1/support/"+ref, nil)
		req.SetPathValue("reference", ref)
		req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_owner"}}))
		rr := httptest.NewRecorder()
		supportLookup(service, uploads, false, "").ServeHTTP(rr, req)
		return rr
	}
	uploaded := &uploadLookupFake{uploaded: "usr_owner"}
	rr := lookup(uploaded)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"recorded"`) || !strings.Contains(rr.Body.String(), `"reporting":"diagnostic_bundle"`) || uploaded.asked != "usr_owner" {
		t.Fatalf("uploaded reference: %d %s (asked %q)", rr.Code, rr.Body.String(), uploaded.asked)
	}
	if strings.Contains(rr.Body.String(), "usr_owner") {
		t.Fatal("lookup leaked the owner id")
	}
	if rr := lookup(&uploadLookupFake{}); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"unavailable"`) {
		t.Fatalf("unknown reference: %d %s", rr.Code, rr.Body.String())
	}
	if rr := lookup(&uploadLookupFake{err: errors.New("database down")}); rr.Code != 503 {
		t.Fatalf("upload lookup failure: %d %s", rr.Code, rr.Body.String())
	}
	if rr := lookup(nil); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"unavailable"`) {
		t.Fatalf("no upload service: %d %s", rr.Code, rr.Body.String())
	}
}

// An operator looking up a reference from a client-only failure finds the bundle the user uploaded for it
// (before, the operator route passed no upload lookup, so such a reference pointed nowhere for support).
func TestOperatorSupportLookupShowsTheUploadedBundle(t *testing.T) {
	ref := supportreport.NewReference()
	lookup := func(uploads supportUploadLookup) *httptest.ResponseRecorder {
		service, _ := supportreport.New(&noFaultSupportStore{}, supportreport.Config{})
		req := httptest.NewRequest("GET", "/v1/admin/support/"+ref, nil)
		req.SetPathValue("reference", ref)
		req.Pattern = "GET /v1/admin/support/{reference}"
		req = req.WithContext(context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_operator", Role: auth.RoleSupport}, Session: auth.Session{OperatorAuthenticatedAt: time.Now()}}))
		rr := httptest.NewRecorder()
		operatorGuard(&operatorAuditFake{}, supportLookup(service, uploads, true, "")).ServeHTTP(rr, req)
		return rr
	}
	uploaded := &uploadLookupFake{uploaded: "usr_target"}
	rr := lookup(uploaded)
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"available"`) || !strings.Contains(rr.Body.String(), `"diagnostic_bundle":{"state":"uploaded"`) || !strings.Contains(rr.Body.String(), `"owner_id":"usr_target"`) || uploaded.asked != "" {
		t.Fatalf("uploaded bundle: %d %s (asked %q)", rr.Code, rr.Body.String(), uploaded.asked)
	}
	if rr := lookup(&uploadLookupFake{}); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"status":"unavailable"`) || !strings.Contains(rr.Body.String(), `"diagnostic_bundle":null`) {
		t.Fatalf("nothing uploaded: %d %s", rr.Code, rr.Body.String())
	}
	if rr := lookup(&uploadLookupFake{err: errors.New("database down")}); rr.Code != 503 {
		t.Fatalf("upload lookup failure: %d %s", rr.Code, rr.Body.String())
	}
}

// A refusal hands out a support reference; it must resolve on the server, so the refusal is stored under that
// exact reference with its code and account (support_07c5d6a6 was a 409 that left nothing to look up).
func TestRefusalIsStoredUnderTheReferenceItsResponseCarries(t *testing.T) {
	store := &supportTestStore{}
	service, _ := supportreport.New(store, supportreport.Config{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { service.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := supportMiddleware(service, logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bindSupportOwner(r.Context(), "usr_owner")
		writeError(w, r, http.StatusConflict, "terminal_host_unavailable", "The machine running this session did not answer.")
	}))
	ref := supportreport.NewReference()
	r := httptest.NewRequest("POST", "/v1/terminal-sessions/s1/share", nil)
	r.Header.Set("Support-Reference", ref)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 409 || !strings.Contains(w.Body.String(), ref) {
		t.Fatalf("refusal response: %d %s", w.Code, w.Body.String())
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		for _, record := range records {
			if record.Reference == ref {
				if record.Outcome != "rejected" || record.OwnerID != "usr_owner" || record.Code != "terminal_host_unavailable" || record.EventID != "" {
					t.Fatalf("stored refusal: %+v", record)
				}
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the refusal's support reference was not stored")
}

// A readiness probe answered "not ready" while the server warms up or drains is expected, not a failure: it gets its
// 503 and nothing is reported (a real provider failure still is: TestReadinessFailureRetainsUnderlyingCause).
func TestReadinessWhileWarmingUpAnswers503WithoutAReport(t *testing.T) {
	store := &supportTestStore{}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = service.Run(runCtx); close(done) }()
	defer func() { cancel(); <-done }()
	router := NewRouter(Options{
		Config: config.Default(), SupportReports: service,
		Logger:           slog.New(slog.NewTextHandler(io.Discard, nil)),
		ReadinessChecker: readinessFunc(func(context.Context) error { return fmt.Errorf("%w: warming up", ErrNotReady) }),
	})
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/readyz", nil)
	request.RemoteAddr = "127.0.0.1:43210"
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness status=%d body=%s", response.Code, response.Body.String())
	}
	time.Sleep(300 * time.Millisecond)
	store.mu.Lock()
	defer store.mu.Unlock()
	if len(store.records) != 0 {
		t.Fatalf("an expected not-ready answer was reported: %+v", store.records)
	}
}

func TestSupportOperationClassifiesOperatorAsAdmin(t *testing.T) {
	for path, want := range map[string]string{
		"/v1/operator/me":     "http_admin",
		"/v1/operator/login":  "http_admin",
		"/v1/admin/overview":  "http_admin",
		"/v1/operations/list": "http_admin",
	} {
		if got := supportOperation(path); got != want {
			t.Errorf("supportOperation(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestNormalAnswersAreNotRecordedAsRefusals(t *testing.T) {
	store := &supportTestStore{}
	service, err := supportreport.New(store, supportreport.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = service.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cases := []struct {
		status int
		code   string
		stored bool
	}{
		{http.StatusBadRequest, "authorization_pending", false},
		{http.StatusNotFound, "not_on_this_server", false},
		{http.StatusNotFound, "config_not_assigned", false},
		{http.StatusUnauthorized, "unauthenticated", true},
		{http.StatusForbidden, "forbidden", true},
		{http.StatusConflict, "bucket_not_configured", true},
	}
	wanted := map[string]bool{}
	for _, tc := range cases {
		ref := supportreport.NewReference()
		if tc.stored {
			wanted[ref] = false
		}
		h := supportMiddleware(service, logger, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeError(w, r, tc.status, tc.code, "msg")
		}))
		r := httptest.NewRequest(http.MethodGet, "/v1/auth/device/token", nil)
		r.Header.Set("Support-Reference", ref)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		store.mu.Lock()
		records := append([]supportreport.Record(nil), store.records...)
		store.mu.Unlock()
		found := 0
		for _, rec := range records {
			if _, ok := wanted[rec.Reference]; !ok {
				t.Fatalf("unexpected normal answer stored: %+v", rec)
			}
			found++
		}
		if found == len(wanted) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("stored %d of %d expected refusals", len(store.records), len(wanted))
}
