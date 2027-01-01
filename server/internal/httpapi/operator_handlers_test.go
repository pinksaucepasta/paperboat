package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorinfra"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorreporting"
	"github.com/pinksaucepasta/paperboat/server/internal/planlimits"
	"github.com/pinksaucepasta/paperboat/server/internal/posthogquery"
)

type operatorAuditFake struct {
	events []audit.Event
	failAt int
}

func (a *operatorAuditFake) Write(_ context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	if len(a.events) == a.failAt {
		return errors.New("offline")
	}
	return nil
}
func operatorTestRequest(method, pattern string, role auth.Role, at time.Time) *http.Request {
	r := httptest.NewRequest(method, "/v1/admin/test", nil)
	r.Pattern = pattern
	r.SetPathValue("operation_id", "op_test")
	r.SetPathValue("mail_id", "op_test")
	r.SetPathValue("account_id", "usr_target")
	r.SetPathValue("serverID", "op_test")
	r.SetPathValue("invitation_id", "op_test")
	r.Header.Set("Operator-Target", "op_test")
	r.Header.Set("Operator-Reason", "ticket_123")
	r.Header.Set("Idempotency-Key", "retry_123")
	return r.WithContext(context.WithValue(r.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_staff", Role: role}, Session: auth.Session{ID: "ses_staff", OperatorAuthenticatedAt: at}}))
}
func TestOperatorCapability(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name, method, route string
		role                auth.Role
		at                  time.Time
		want                int
	}{
		{"support_read", "GET", "GET /v1/admin/accounts/{account_id}", auth.RoleSupport, now, 200},
		{"billing_read", "GET", "GET /v1/admin/accounts/{account_id}", auth.RoleBilling, now, 200},
		{"operations_no_accounts", "GET", "GET /v1/admin/accounts/{account_id}", auth.RoleOperations, now, 403},
		{"user_denied", "GET", "GET /v1/admin/accounts/{account_id}", auth.Role("user"), now, 403},
		{"worker_denied", "GET", "GET /v1/admin/accounts/{account_id}", auth.Role("system_worker"), now, 403},
		{"support_no_mutation", "POST", "POST /v1/admin/control-operations/{operation_id}/recover", auth.RoleSupport, now, 403},
		{"ops_recover", "POST", "POST /v1/admin/control-operations/{operation_id}/recover", auth.RoleOperations, now, 200},
		{"support_no_redrive", "POST", "POST /v1/admin/transactional-mails/{mail_id}/redrive", auth.RoleSupport, now, 403},
		{"ops_redrive", "POST", "POST /v1/admin/transactional-mails/{mail_id}/redrive", auth.RoleOperations, now, 200},
		{"ops_list_failed_mail", "GET", "GET /v1/admin/transactional-mails", auth.RoleOperations, now, 200},
		{"billing_no_control", "POST", "POST /v1/admin/control-operations/{operation_id}/recover", auth.RoleBilling, now, 403},
		{"admin_read", "GET", "GET /v1/admin/accounts/{account_id}", auth.RoleAdmin, now, 200},
		{"admin_write", "POST", "POST /v1/admin/control-operations/{operation_id}/recover", auth.RoleAdmin, now, 200},
		{"unknown_denied", "GET", "GET /v1/admin/new-route", auth.RoleAdmin, now, 403},
		{"operations_read_installation", "GET", "GET /v1/admin/selfhost/servers/{serverID}", auth.RoleOperations, now, 200},
		{"operations_adds_no_node", "POST", "POST /v1/admin/selfhost/joins", auth.RoleOperations, now, 403},
		{"operations_changes_no_node", "PATCH", "PATCH /v1/admin/selfhost/servers/{serverID}", auth.RoleOperations, now, 403},
		{"operations_removes_no_node", "DELETE", "DELETE /v1/admin/selfhost/servers/{serverID}", auth.RoleOperations, now, 403},
		{"admin_changes_a_node", "PATCH", "PATCH /v1/admin/selfhost/servers/{serverID}", auth.RoleAdmin, now, 200},
		{"admin_read_installation", "GET", "GET /v1/admin/selfhost/servers/{serverID}", auth.RoleAdmin, now, 200},
		{"support_no_installation", "GET", "GET /v1/admin/selfhost/servers/{serverID}", auth.RoleSupport, now, 403},
		{"billing_no_installation", "GET", "GET /v1/admin/selfhost/servers/{serverID}", auth.RoleBilling, now, 403},
		{"support_reads_a_customers_servers", "GET", "GET /v1/admin/accounts/{account_id}/servers", auth.RoleSupport, now, 200},
		{"operations_no_customers_servers", "GET", "GET /v1/admin/accounts/{account_id}/servers", auth.RoleOperations, now, 403},
		{"admin_lists_invitations", "GET", "GET /v1/admin/users/invitations", auth.RoleAdmin, now, 200},
		{"support_lists_no_invitations", "GET", "GET /v1/admin/users/invitations", auth.RoleSupport, now, 403},
		{"admin_revokes_an_invitation", "DELETE", "DELETE /v1/admin/users/invitations/{invitation_id}", auth.RoleAdmin, now, 200},
		{"support_revokes_no_invitation", "DELETE", "DELETE /v1/admin/users/invitations/{invitation_id}", auth.RoleSupport, now, 403},
		{"user_no_installation", "GET", "GET /v1/admin/selfhost/servers/{serverID}", auth.Role("user"), now, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &operatorAuditFake{}
			called := false
			w := httptest.NewRecorder()
			r := operatorTestRequest(tc.method, tc.route, tc.role, tc.at)
			operatorGuard(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true; w.Write([]byte("safe")) })).ServeHTTP(w, r)
			if w.Code != tc.want || called != (tc.want == 200) {
				t.Fatalf("status %d called %t", w.Code, called)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("a staff response may not be cached")
			}
			// Written: opening a customer's record, and a change that was refused. A change that happened is its service's to write.
			want := 0
			if tc.want == 200 && operatorPolicies[tc.route].event == customerRecordOpened || tc.want != 200 && tc.method != "GET" {
				want = 1
			}
			if len(a.events) != want {
				t.Fatalf("%d events, want %d: %+v", len(a.events), want, a.events)
			}
			if want == 1 && tc.want != 200 && (a.events[0].Result != audit.ResultDenied || a.events[0].Reason != "forbidden" || a.events[0].EventType != operatorPolicies[tc.route].event) {
				t.Fatalf("refused change recorded as %+v", a.events[0])
			}
		})
	}
}

// A change the server broke off may have happened, so the log does not say that it was refused.
func TestOperatorGuardRecordsABrokenOffChangeAsFailed(t *testing.T) {
	for status, want := range map[int]string{409: audit.ResultDenied, 503: audit.ResultFailed} {
		a := &operatorAuditFake{}
		r := operatorTestRequest("POST", "POST /v1/admin/control-operations/{operation_id}/recover", auth.RoleAdmin, time.Now())
		operatorGuard(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { writeError(w, r, status, "some_code", "No.") })).ServeHTTP(httptest.NewRecorder(), r)
		if len(a.events) != 1 || a.events[0].Result != want {
			t.Errorf("%d recorded as %+v, want %s", status, a.events, want)
		}
	}
}

func TestOperatorReadErrorMapsOnlyPureExpectedCauses(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{name: "forbidden", err: operator.ErrForbidden, status: http.StatusForbidden, code: "forbidden"},
		{name: "repeated pure forbidden", err: errors.Join(operator.ErrForbidden, operator.ErrForbidden), status: http.StatusForbidden, code: "forbidden"},
		{name: "invalid", err: operator.ErrInvalid, status: http.StatusBadRequest, code: "invalid_request"},
		{name: "not found", err: operator.ErrNotFound, status: http.StatusNotFound, code: "not_found"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req, logs, _ := diagnosticRequest("/v1/admin/accounts/usr_target")
			response := httptest.NewRecorder()
			writeOperatorReadError(response, req, test.err)
			if response.Code != test.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), test.status)
			}
			var body ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error.Code != test.code {
				t.Fatalf("error code=%q, want %q", body.Error.Code, test.code)
			}
			if logs.Len() != 0 {
				t.Fatalf("pure expected response emitted unexpected failure log: %s", logs.String())
			}
		})
	}
}

func TestOperatorReadErrorReportsMixedFailuresOnceAndSafely(t *testing.T) {
	expected := []struct {
		name string
		err  error
	}{
		{name: "forbidden", err: operator.ErrForbidden},
		{name: "invalid", err: operator.ErrInvalid},
		{name: "not found", err: operator.ErrNotFound},
	}
	for _, item := range expected {
		t.Run(item.name, func(t *testing.T) {
			req, logs, reference := diagnosticRequest("/v1/admin/accounts/usr_target")
			private := errors.New("OPERATOR_PRIVATE_DATABASE_DETAIL")
			err := errors.Join(item.err, syscall.EIO, private)
			response := httptest.NewRecorder()
			writeOperatorReadError(response, req, err)
			if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), private.Error()) {
				t.Fatalf("mixed read failure response=%d %s", response.Code, response.Body.String())
			}
			var body ErrorResponse
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Error.Code != "operator_unavailable" || body.Error.SupportReference != reference || body.Error.CorrelationID != "correlation_fault_01" {
				t.Fatalf("response lost safe code/reference: %+v", body.Error)
			}
			var event map[string]any
			if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
				t.Fatalf("expected exactly one structured failure: %v; logs=%s", err, logs.String())
			}
			if event["stage"] != "http_handler" || event["code"] != "operator_unavailable" || event["cause"] != "system_error" || event["errno"] != float64(syscall.EIO) || event["http_status"] != float64(http.StatusServiceUnavailable) || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" || event["request_id"] != "request_fault_01" {
				t.Fatalf("failure record lost operational cause or identity: %v", event)
			}
			if strings.Contains(logs.String(), private.Error()) {
				t.Fatal("failure log exposed private database detail")
			}
		})
	}
}

func TestOperatorReadClosedPoolUsesUnavailableFinalOwner(t *testing.T) {
	dsn := "postgres://127.0.0.1:1/paperboat_operator_closedpool_test?sslmode=disable"
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal("test database DSN is not isolated")
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatalf("open isolated test database: %T", err)
	}
	defer store.Close()
	service := operator.NewService(store)
	if err := store.Close(); err != nil {
		t.Fatalf("close isolated test database: %T", err)
	}

	req, logs, reference := diagnosticRequest("/v1/admin/accounts/usr_target")
	req.SetPathValue("account_id", "usr_target")
	ctx := context.WithValue(req.Context(), authContextKey{}, principal{User: auth.User{ID: "usr_operator", Role: auth.RoleAdmin}})
	response := httptest.NewRecorder()
	operatorRead(service, "account", "account_id").ServeHTTP(response, req.WithContext(ctx))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed database became an expected denial: status=%d body=%s", response.Code, response.Body.String())
	}
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "operator_unavailable" || body.Error.SupportReference != reference || body.Error.CorrelationID != "correlation_fault_01" {
		t.Fatalf("closed-pool response lost safe fault identity: %+v", body.Error)
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatalf("expected exactly one safe structured failure: %v; logs=%s", err, logs.String())
	}
	if event["stage"] != "http_handler" || event["code"] != "operator_unavailable" || event["http_status"] != float64(http.StatusServiceUnavailable) || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" || event["request_id"] != "request_fault_01" {
		t.Fatalf("closed-pool report lost final-owner identity: %v", event)
	}
	if cause, ok := event["cause"].(string); !ok || cause == "" || event["error_type"] == "" {
		t.Fatalf("closed-pool report lost bounded cause metadata: %v", event)
	}
}

func TestOperatorMutationErrorReportsMixedFailureOnceAndSafely(t *testing.T) {
	for _, test := range []struct {
		name   string
		err    error
		status int
	}{
		{name: "forbidden", err: operatoractions.ErrForbidden, status: http.StatusForbidden},
		{name: "invalid", err: operatoractions.ErrInvalid, status: http.StatusBadRequest},
		{name: "not found", err: operatoractions.ErrNotFound, status: http.StatusNotFound},
		{name: "conflict", err: operatoractions.ErrConflict, status: http.StatusConflict},
		{name: "plan limit", err: fmt.Errorf("enable: %w", &planlimits.LimitError{Kind: planlimits.RawTunnels, Plan: planlimits.Pro, Limit: 10, Used: 10}), status: http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			req, logs, _ := diagnosticRequest("/v1/admin/nodes/node_test/drain")
			response := httptest.NewRecorder()
			if !operatorMutationError(response, req, test.err) {
				t.Fatal("expected the mutation error owner to handle the error")
			}
			if response.Code != test.status {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), test.status)
			}
			if logs.Len() != 0 {
				t.Fatalf("pure expected response emitted an operational fault: %s", logs.String())
			}
		})
	}

	req, logs, reference := diagnosticRequest("/v1/admin/nodes/node_test/drain")
	private := errors.New("OPERATOR_ACTION_PRIVATE_DETAIL")
	operational := errors.Join(operatoractions.ErrConflict, syscall.EIO, private)
	response := httptest.NewRecorder()
	if !operatorMutationError(response, req, operational) {
		t.Fatal("expected the mutation error owner to handle the error")
	}
	if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), private.Error()) {
		t.Fatalf("mixed failure response=%d body=%s", response.Code, response.Body.String())
	}
	var body ErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Code != "operator_unavailable" || body.Error.SupportReference != reference || body.Error.CorrelationID != "correlation_fault_01" {
		t.Fatalf("response lost safe failure identity: %+v", body.Error)
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatalf("expected exactly one structured failure: %v; logs=%s", err, logs.String())
	}
	if event["stage"] != "http_handler" || event["code"] != "operator_unavailable" || event["cause"] != "system_error" || event["errno"] != float64(syscall.EIO) || event["http_status"] != float64(http.StatusServiceUnavailable) || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" || event["request_id"] != "request_fault_01" {
		t.Fatalf("failure report lost its original cause or identity: %v", event)
	}
	if strings.Contains(logs.String(), private.Error()) {
		t.Fatal("operational failure log exposed private detail")
	}
}

func TestOperatorConfirmationAndReason(t *testing.T) {
	const pause = "POST /v1/admin/tunnels/{tunnel_id}/disable"
	for _, tc := range []struct {
		name, route, header, value string
		status                     int // the service's answer
		want                       int
		called                     bool
		denied                     string
	}{
		{"success", pause, "", "", 200, 200, true, ""},
		{"plain words", pause, "Operator-Reason", "Phishing%20page%20%E2%80%94%20ticket%2012", 200, 200, true, ""},
		{"service refuses", pause, "", "", 409, 409, true, "operator_conflict"},
		{"wrong target", pause, "Operator-Target", "op_other", 200, 400, false, "operator_confirmation_required"},
		{"missing key", pause, "Idempotency-Key", "", 200, 400, false, "operator_confirmation_required"},
		{"missing reason", pause, "Operator-Reason", "", 200, 400, false, "operator_reason_required"},
		{"line break in reason", pause, "Operator-Reason", "a%0Ab", 200, 400, false, "operator_reason_required"},
		{"reason too long", pause, "Operator-Reason", strings.Repeat("x", audit.MaxText+1), 200, 400, false, "operator_reason_required"},
		{"no reason needed", "POST /v1/admin/tunnels/{tunnel_id}/enable", "Operator-Reason", "", 200, 200, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &operatorAuditFake{}
			called := false
			r := operatorTestRequest("POST", tc.route, auth.RoleAdmin, time.Now())
			r.SetPathValue("tunnel_id", "op_test")
			if tc.header != "" {
				r.Header.Set(tc.header, tc.value)
			}
			w := httptest.NewRecorder()
			operatorGuard(a, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if tc.name == "plain words" && r.Header.Get("Operator-Reason") != "Phishing page \u2014 ticket 12" {
					t.Errorf("the service reads the reason %q", r.Header.Get("Operator-Reason"))
				}
				if tc.status != 200 {
					writeError(w, r, tc.status, "operator_conflict", "No.")
				}
			})).ServeHTTP(w, r)
			if w.Code != tc.want || called != tc.called {
				t.Fatalf("status %d called %t", w.Code, called)
			}
			if tc.denied == "" {
				if len(a.events) != 0 {
					t.Fatalf("the guard wrote %+v; the service writes what happened", a.events)
				}
				return
			}
			if len(a.events) != 1 || a.events[0].Result != audit.ResultDenied || a.events[0].Reason != tc.denied || a.events[0].EventType != "tunnel.paused" || a.events[0].ResourceType != "tunnel" || a.events[0].ResourceID != "op_test" {
				t.Fatalf("events %+v, want one refusal with %s", a.events, tc.denied)
			}
		})
	}
}

// A customer's record is not shown when that cannot be recorded, and it is recorded once an hour per operator and record.
func TestOperatorOpeningACustomerRecordIsRecordedFirst(t *testing.T) {
	const account = "GET /v1/admin/accounts/{account_id}"
	a := &operatorAuditFake{failAt: 1}
	w := httptest.NewRecorder()
	operatorGuard(a, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("shown without a record") })).ServeHTTP(w, operatorTestRequest("GET", account, auth.RoleAdmin, time.Now()))
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	a = &operatorAuditFake{}
	for range 2 {
		operatorGuard(a, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(httptest.NewRecorder(), operatorTestRequest("GET", account, auth.RoleAdmin, time.Now()))
	}
	if len(a.events) != 2 || a.events[0].ResourceType != "account" || a.events[0].ResourceID != "usr_target" || a.events[0].IdempotencyKey == "" {
		t.Fatalf("events %+v", a.events)
	}
}

// Every change of the admin panel has a name in the audit log, and no read but opening a customer's record has one.
func TestOperatorPoliciesNameTheirEvents(t *testing.T) {
	for route, policy := range operatorPolicies {
		method, path, _ := strings.Cut(route, " ")
		switch {
		case method == http.MethodGet && policy.event != "" && policy.event != customerRecordOpened, policy.event != "" && !audit.Known(policy.event):
			t.Errorf("%s: event %q", route, policy.event)
		case method != http.MethodGet && policy.event == "" && path != "/v1/admin/selfhost/servers/{serverID}/port-check" && path != "/v1/admin/updates/check" && path != "/v1/admin/private-domains/{domain_id}/check" && path != "/v1/admin/settings/github/setups" && path != "/v1/admin/settings/mail/test" && path != "/v1/admin/bell/read": // these only look, begin what another route finishes, or keep what the operator read
			t.Errorf("%s changes something and has no event", route)
		case policy.event != "" && operatorTargetKind(route) == "operator_target":
			t.Errorf("%s: its target has no kind", route)
		}
	}
}

func TestOperatorNilAuditBearerAndBoundedResponse(t *testing.T) {
	r := operatorTestRequest("GET", "GET /v1/admin/accounts/{account_id}", auth.RoleAdmin, time.Now())
	w := httptest.NewRecorder()
	operatorGuard(nil, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("nil audit allowed") })).ServeHTTP(w, r)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
	p, _ := principalFromContext(r.Context())
	p.Client = &auth.ClientPrincipal{}
	r = r.WithContext(context.WithValue(r.Context(), authContextKey{}, p))
	w = httptest.NewRecorder()
	operatorGuard(&operatorAuditFake{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("bearer allowed") })).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
	r = operatorTestRequest("GET", "GET /v1/admin/accounts/{account_id}", auth.RoleAdmin, time.Now())
	w = httptest.NewRecorder()
	operatorGuard(&operatorAuditFake{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", operatorResponseLimit+1)))
	})).ServeHTTP(w, r)
	if w.Code != 503 || w.Body.Len() > 1024 {
		t.Fatal("unbounded disclosure")
	}
}
func TestEveryOperatorRouteHasPolicyAndGuard(t *testing.T) {
	source, err := os.ReadFile("router.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := regexp.MustCompile(`mux.Handle\("((?:GET|POST|DELETE|PUT|PATCH) /v1/admin/[^\"]+)", ([^\n]+)`).FindAllStringSubmatch(string(source), -1)
	if len(routes) < 12 {
		t.Fatal("route inventory unexpectedly empty")
	}
	for _, m := range routes {
		if _, ok := operatorPolicies[m[1]]; !ok {
			t.Errorf("route lacks policy: %s", m[1])
		}
		if !strings.HasPrefix(m[2], "operatorRoute(opts,") {
			t.Errorf("route bypasses staff guard: %s", m[1])
		}
	}
}

// Routes built in loops or helpers are invisible to the router.go scan above; walk the
// real registration and the documented surface so no admin route is denied by a missing policy.
func TestEveryRegisteredAdminRouteHasPolicy(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerOperatorInfrastructure(mux, Options{OperatorInfrastructure: &operatorinfra.Service{}})
	param := regexp.MustCompile(`\{[^}]+\}`)
	registered := 0
	for path, ops := range doc.Paths {
		if !strings.HasPrefix(path, "/v1/admin/") {
			continue
		}
		for method, operation := range ops {
			if planned(operation) {
				continue
			}
			m := strings.ToUpper(method)
			if m != "GET" && m != "POST" && m != "PUT" && m != "PATCH" && m != "DELETE" {
				continue
			}
			route := m + " " + path
			if _, ok := operatorPolicies[route]; !ok {
				t.Errorf("documented admin route lacks policy: %s", route)
			}
			_, pattern := mux.Handler(httptest.NewRequest(m, param.ReplaceAllString(path, "x_test"), nil))
			if strings.HasPrefix(pattern, m+" /v1/admin/") {
				registered++
				if _, ok := operatorPolicies[pattern]; !ok {
					t.Errorf("registered admin route lacks policy: %s", pattern)
				}
			}
		}
	}
	if registered < 10 {
		t.Fatalf("infrastructure route walk found only %d routes", registered)
	}
}

func TestOperatorDrainMoveAllowedForAdmin(t *testing.T) {
	r := operatorTestRequest("POST", "POST /v1/admin/nodes/{node_id}/drain-move", auth.RoleAdmin, time.Now())
	r.SetPathValue("node_id", "node_test")
	r.Header.Set("Operator-Target", "node_test")
	called := false
	w := httptest.NewRecorder()
	operatorGuard(&operatorAuditFake{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true })).ServeHTTP(w, r)
	if w.Code == 403 || !called {
		t.Fatalf("admin drain-move denied: status %d called %t", w.Code, called)
	}
	for _, role := range []auth.Role{auth.RoleOperations, auth.RoleSupport, auth.RoleBilling, auth.Role("user")} {
		r := operatorTestRequest("POST", "POST /v1/admin/nodes/{node_id}/drain-move", role, time.Now())
		r.SetPathValue("node_id", "node_test")
		r.Header.Set("Operator-Target", "node_test")
		w := httptest.NewRecorder()
		operatorGuard(&operatorAuditFake{}, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatalf("%s allowed drain-move", role) })).ServeHTTP(w, r)
		if w.Code != 403 {
			t.Fatalf("%s drain-move status %d, want 403", role, w.Code)
		}
	}
}

func TestOperatorOpenAPIRequiresSeparateOperatorSurface(t *testing.T) {
	raw, err := os.ReadFile("../../docs/openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	type operationDocument struct {
		Security   []map[string]any `json:"security"`
		Parameters []map[string]any `json:"parameters"`
		Capability string           `json:"x-operator-capability"`
	}
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}

	if err = json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for route, policy := range operatorPolicies {
		method, path, _ := strings.Cut(route, " ")
		rawOperation, ok := doc.Paths[path][strings.ToLower(method)]
		var op operationDocument
		if ok {
			if err := json.Unmarshal(rawOperation, &op); err != nil {
				t.Fatal(err)
			}
		}
		if !ok {
			t.Errorf("undocumented route %s", route)
			continue
		}
		if op.Capability != policy.capability || len(op.Security) != 1 {
			t.Errorf("missing capability or ambiguous authentication %s", route)
			continue
		}
		if _, ok = op.Security[0]["operatorCookie"]; !ok {
			t.Errorf("missing operator authentication %s", route)
		}
		if _, ok = op.Security[0]["cookieSession"]; ok {
			t.Errorf("customer session accepted %s", route)
		}
		if method != "GET" {
			if _, ok = op.Security[0]["csrfHeader"]; !ok {
				t.Errorf("missing conjunctive CSRF %s", route)
			}
			for _, name := range []string{"Operator-Target", "Operator-Reason"} {
				found := false
				for _, param := range op.Parameters {
					found = found || param["name"] == name && (param["required"] == true || name == "Operator-Reason" && !policy.reason)
				}
				if !found {
					t.Errorf("missing %s on %s", name, route)
				}
			}
		}
	}
}

func TestOperatorFilterTargetKeepsOnlyKnownNonEmptyFirstValues(t *testing.T) {
	query, _ := url.ParseQuery("q=a&q=b&status=&evil=1&state=online")
	if got := operatorFilterTarget(query, []string{"q", "status", "state"}); got != "q=a&state=online" {
		t.Fatalf("target=%q", got)
	}
}

func TestMachinesCapabilityIsForSupportBillingAndOperationsStaff(t *testing.T) {
	for role, want := range map[auth.Role]bool{auth.RoleAdmin: true, auth.RoleSupport: true, auth.RoleBilling: true, auth.RoleOperations: true, auth.Role("user"): false} {
		if got := operatorAllowed(role, "machines"); got != want {
			t.Errorf("machines for %s = %v, want %v", role, got, want)
		}
	}
}

// ownNumbers is the server's own source, unreadable for 90 days.
type ownNumbers struct{}

func (ownNumbers) Site(context.Context, int) (posthogquery.Site, error) {
	return posthogquery.Site{}, posthogquery.ErrNotConfigured
}

func (ownNumbers) Console(_ context.Context, days int) (posthogquery.Console, error) {
	if days == 90 {
		return posthogquery.Console{}, errors.New("no database")
	}
	return posthogquery.Console{Online: 4}, nil
}

func TestAnalyticsRoutesAreAdminOnlyAndSayWhatIsMissing(t *testing.T) {
	for _, route := range []string{"GET /v1/admin/analytics/site", "GET /v1/admin/analytics/console"} {
		if operatorPolicies[route].capability != "admin" {
			t.Errorf("%s must be admin only", route)
		}
	}
	set := func(cfg posthogquery.Config, err error) analytics.Sources {
		return analytics.Sources{Own: ownNumbers{}, PostHog: &posthogquery.Live{Current: func(context.Context) (posthogquery.Config, error) { return cfg, err }}}
	}
	refuses := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer refuses.Close()
	down := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	defer down.Close()
	project := func(host *httptest.Server) posthogquery.Config {
		return posthogquery.Config{Host: host.URL, ProjectID: "1", Key: "k", Client: host.Client()}
	}
	off, on := set(posthogquery.Config{}, nil), set(project(down), nil)
	for _, tc := range []struct {
		handler http.Handler
		path    string
		code    int
		body    string
	}{
		{analyticsRead(off, siteRead), "/x", 503, `analytics_not_configured`},
		{analyticsRead(off, consoleRead), "/x", 200, `"online":4`},
		{analyticsRead(off, consoleRead), "/x?days=90", 503, `analytics_read_failed`},
		{analyticsRead(on, consoleRead), "/x", 503, `analytics_unavailable`},
		{analyticsRead(set(project(refuses), nil), consoleRead), "/x", 503, `analytics_key_needed`},
		{analyticsRead(set(posthogquery.Config{}, analytics.ErrKeyLost), consoleRead), "/x", 503, `analytics_key_needed`},
		{analyticsRead(off, siteRead), "/x?days=nope", 400, `invalid_request`},
		{analyticsRead(on, consoleRead), "/x?days=5", 400, `invalid_request`},
	} {
		w := httptest.NewRecorder()
		tc.handler.ServeHTTP(w, httptest.NewRequest("GET", tc.path, nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body.String())
		}
	}
}

func TestTrackerDetailSaysWhatWentWrong(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
		body string
	}{
		{operatorreporting.ErrInvalid, 400, `invalid_request`},
		{operatorreporting.ErrNotFound, 404, `not_found`},
		{operatorreporting.ErrUnavailable, 503, `operator_evidence_unavailable`},
		{nil, 200, `"frames"`},
	} {
		w := httptest.NewRecorder()
		trackerDetail(func(*http.Request) (operatorreporting.Detail, error) {
			return operatorreporting.Detail{Frames: []operatorreporting.Frame{}}, tc.err
		}).ServeHTTP(w, httptest.NewRequest("GET", "/v1/admin/sentry/events/x", nil))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.body) {
			t.Errorf("%v: %d %s", tc.err, w.Code, w.Body)
		}
	}
}
