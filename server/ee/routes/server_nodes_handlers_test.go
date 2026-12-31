package routes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/ee/servernodes"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/credentials"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

func openStore(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err = db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	return store
}

// signedInOperator is the router with this package's server-node routes and a request maker signed in as a new
// administrator with a second factor. Before the sign-in it checks that nobody else reaches the routes.
func signedInOperator(t *testing.T, store *db.DB) operatorRequest {
	t.Helper()
	ctx := context.Background()
	email := "operator-" + supportreport.NewReference() + "@example.test"
	operators := &operatorauth.Service{Store: store, BootstrapEmail: email, SecretKey: "operator-test-encryption-key"}
	cfg := config.Default()
	cfg.HTTP.AllowedOrigins = []string{"http://localhost:3000"}
	cfg.HTTP.BrowserLoginOrigin = "http://localhost:3000"
	cfg.HTTP.AdminOrigin = "http://localhost:3200"
	nodes := &servernodes.Enroller{DB: store, Config: cfg, Dial: func(_ context.Context, a string) (string, error) { return a, nil }}
	router := httpapi.NewRouter(httpapi.Options{Config: cfg, OperatorAuth: operators, OperatorAudit: audit.NewWriter(store),
		Extend: func(mux *http.ServeMux, opts httpapi.Options) { registerServerNodes(mux, opts, nodes) },
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	cookies := map[string]*http.Cookie{}
	csrf := ""
	request := func(method, path, body string, withCSRF bool, extra ...map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", "http://localhost:3200")
		r.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		if withCSRF {
			r.Header.Set("X-CSRF-Token", csrf)
		}
		for _, headers := range extra {
			for key, value := range headers {
				r.Header.Set(key, value)
			}
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, r)
		for _, cookie := range response.Result().Cookies() {
			cookies[cookie.Name] = cookie
		}
		return response
	}
	for _, c := range [][2]string{{"GET", "/v1/admin/server-nodes"}, {"POST", "/v1/admin/server-nodes/enrollments"}} {
		if r := request(c[0], c[1], `{"address":"127.0.0.1:1","code":"x"}`, false); r.Code != 401 && r.Code != 403 {
			t.Fatalf("nobody signed in reached %s %s: %d %s", c[0], c[1], r.Code, r.Body.String())
		}
	}
	token, err := operators.SetupToken()
	if err != nil {
		t.Fatal(err)
	}
	account, _ := json.Marshal(map[string]string{"email": email, "token": token, "password": "operator test password for server nodes", "name": "Root"})
	answer := func(r *httptest.ResponseRecorder, into any) {
		t.Helper()
		if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), into) != nil {
			t.Fatalf("operator sign-in: %d %s", r.Code, r.Body.String())
		}
	}
	var setup struct {
		Data struct {
			CSRFToken string `json:"csrf_token"`
		} `json:"data"`
	}
	answer(request("POST", "/v1/operator/setup", string(account), false), &setup)
	csrf = setup.Data.CSRFToken
	var enrolment struct {
		Data struct {
			Secret string `json:"secret"`
		} `json:"data"`
	}
	answer(request("POST", "/v1/operator/mfa/enroll", "", true), &enrolment)
	code, err := credentials.TOTPCode(enrolment.Data.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var confirmed map[string]any
	answer(request("POST", "/v1/operator/mfa/enroll/confirm", `{"code":"`+code+`"}`, true), &confirmed)
	t.Cleanup(func() {
		for _, q := range []string{`DELETE FROM audit_events WHERE actor_user_id IN (SELECT id FROM operator_accounts WHERE email=$1)`,
			`DELETE FROM operator_bootstrap WHERE operator_id IN (SELECT id FROM operator_accounts WHERE email=$1)`,
			`DELETE FROM operator_accounts WHERE email=$1`} {
			_, _ = store.Pool().Exec(ctx, q, email)
		}
	})
	return request
}

type operatorRequest func(method, path, body string, csrf bool, extra ...map[string]string) *httptest.ResponseRecorder

// The operator's server-node routes: nobody else reaches them; confirmation headers, malformed input, the error
// shapes, a real enrollment and the list.
func TestServerNodeRoutesPostgres(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	request := signedInOperator(t, store)
	const path = "/v1/admin/server-nodes/enrollments"
	u, code, err := servernodes.NewUnenrolled("mumbai", "slot-64", "127.0.0.1", "203.0.113.20", "v-test", "c-test", filepath.Join(t.TempDir(), "node.json"))
	if err != nil {
		t.Fatal(err)
	}
	node := httptest.NewUnstartedServer(u)
	node.TLS = u.TLSConfig()
	node.StartTLS()
	defer node.Close()
	addr := strings.TrimPrefix(node.URL, "https://")
	_, _ = store.Pool().Exec(ctx, `DELETE FROM paperboat.control_server_nodes WHERE id='mumbai-slot-64'`)
	defer store.Pool().Exec(ctx, `DELETE FROM paperboat.control_server_nodes WHERE id='mumbai-slot-64'`)
	confirm := func(target string) map[string]string {
		return map[string]string{"Operator-Target": target, "Operator-Reason": "server-node-test", "Idempotency-Key": "server-node-" + target}
	}
	body := func(address, code string) string {
		b, _ := json.Marshal(map[string]string{"address": address, "code": code})
		return string(b)
	}
	expect := func(name string, r *httptest.ResponseRecorder, status int, errCode string) {
		t.Helper()
		var got struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if r.Code != status || json.Unmarshal(r.Body.Bytes(), &got) != nil || got.Error.Code != errCode || got.Error.Message == "" {
			t.Fatalf("%s: want %d %s, got %d %s", name, status, errCode, r.Code, r.Body.String())
		}
	}
	expect("unconfirmed", request("POST", path, body(addr, code), true), 400, "operator_confirmation_required")
	expect("malformed", request("POST", path, `{"address":`, true, confirm("server-nodes")), 400, "validation_failed")
	expect("unknown field", request("POST", path, `{"address":"`+addr+`","code":"x","extra":1}`, true, confirm(addr)), 400, "validation_failed")
	expect("bad code", request("POST", path, body(addr, "pbs1.short.code"), true, confirm(addr)), 400, "invalid_request")
	wrongPin := "pbs1." + strings.Repeat("A", 43) + code[strings.LastIndex(code, "."):]
	expect("wrong pin", request("POST", path, body(addr, wrongPin), true, confirm(addr)), 403, "claim_code_mismatch")
	closed := httptest.NewServer(http.NotFoundHandler())
	closedAddr := strings.TrimPrefix(closed.URL, "http://")
	closed.Close()
	expect("unreachable", request("POST", path, body(closedAddr, code), true, confirm(closedAddr)), 502, "server_node_unreachable")

	ok := request("POST", path, body(addr, code), true, confirm(addr))
	var enrolled struct {
		Data servernodes.Status `json:"data"`
	}
	if ok.Code != 200 || json.Unmarshal(ok.Body.Bytes(), &enrolled) != nil || enrolled.Data.ID != "mumbai-slot-64" || enrolled.Data.State != "registered" {
		t.Fatalf("enroll: %d %s", ok.Code, ok.Body.String())
	}
	if strings.Contains(ok.Body.String(), "dsn") || strings.Contains(ok.Body.String(), "secret") {
		t.Fatal("enrollment answer disclosed the delivered config")
	}
	expect("replayed code", request("POST", path, body(addr, code), true, confirm(addr)), 409, "server_node_exists")
	nodeAction := func(id, action string) *httptest.ResponseRecorder {
		return request("POST", "/v1/admin/server-nodes/"+id+"/"+action, `{}`, true, confirm(id))
	}
	if r := nodeAction("mumbai-slot-64", "drain"); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"draining"`) {
		t.Fatalf("drain: %d %s", r.Code, r.Body.String())
	}
	// A drain is reversible while the node still beats: resume puts it back to active.
	if r := nodeAction("mumbai-slot-64", "resume"); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"active"`) {
		t.Fatalf("resume: %d %s", r.Code, r.Body.String())
	}
	expect("resume an active node", nodeAction("mumbai-slot-64", "resume"), 409, "server_node_state_conflict")
	expect("unconfirmed resume", request("POST", "/v1/admin/server-nodes/mumbai-slot-64/resume", `{}`, true), 400, "operator_confirmation_required")
	expect("resume unknown node", nodeAction("mumbai-slot-63", "resume"), 404, "server_node_not_found")
	if r := nodeAction("mumbai-slot-64", "drain"); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"draining"`) {
		t.Fatalf("drain again: %d %s", r.Code, r.Body.String())
	}
	if _, err := store.Pool().Exec(ctx, `UPDATE paperboat.control_server_nodes SET last_seen_at=now()-interval '1 hour' WHERE id='mumbai-slot-64'`); err != nil {
		t.Fatal(err)
	}
	expect("resume a drained node that exited", nodeAction("mumbai-slot-64", "resume"), 409, "server_node_stopped")
	expect("unconfirmed drain", request("POST", "/v1/admin/server-nodes/mumbai-slot-64/drain", `{}`, true), 400, "operator_confirmation_required")
	expect("unknown node", nodeAction("mumbai-slot-63", "remove"), 404, "server_node_not_found")
	listed := request("GET", "/v1/admin/server-nodes", "", false)
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), `"mumbai-slot-64"`) {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	if r := nodeAction("mumbai-slot-64", "remove"); r.Code != 200 || !strings.Contains(r.Body.String(), `"state":"removed"`) {
		t.Fatalf("remove: %d %s", r.Code, r.Body.String())
	}
	expect("remove twice", nodeAction("mumbai-slot-64", "remove"), 409, "server_node_state_conflict")
}

// Every enrollment failure maps to one status and code; an infrastructure cause never hides behind a domain one.
func TestServerNodeErrorShapes(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		code   string
	}{
		{servernodes.ErrInvalid, 400, "invalid_request"},
		{servernodes.ErrUnauthorized, 403, "claim_code_mismatch"},
		{servernodes.ErrExpired, 410, "claim_code_expired"},
		{servernodes.ErrUsed, 409, "server_node_exists"},
		{servernodes.ErrNotFound, 404, "server_node_not_found"},
		{servernodes.ErrState, 409, "server_node_state_conflict"},
		{servernodes.ErrStale, 409, "server_node_stopped"},
		{errors.Join(servernodes.ErrUnreachable, syscall.ECONNREFUSED), 502, "server_node_unreachable"},
	} {
		request := httptest.NewRequest(http.MethodPost, "/v1/admin/server-nodes/enrollments", nil)
		response := httptest.NewRecorder()
		serverNodeError(response, request, tc.err)
		if response.Code != tc.status || !strings.Contains(response.Body.String(), `"`+tc.code+`"`) {
			t.Fatalf("%v: %d %s", tc.err, response.Code, response.Body.String())
		}
	}
}
