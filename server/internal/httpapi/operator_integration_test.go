package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/filestorage/filestoragetest"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatoractions"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorinfra"
	"github.com/pinksaucepasta/paperboat/server/internal/selfhost"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/server/internal/transactionalmail"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail/smtpmailtest"
)

// passkeyVerifier answers every sign-in with one staff profile.
type passkeyVerifier struct{ subject string }

func (v passkeyVerifier) VerifyCallback(context.Context, auth.CallbackInput) (auth.SignInProfile, error) {
	return auth.SignInProfile{Subject: v.subject, Email: "staff@example.test", EmailVerified: true, AuthenticationMethod: "Passkey",
		SessionID: "session_" + strconv.FormatInt(time.Now().UnixNano(), 10), RefreshToken: "refresh_test", AccessExpiresAt: time.Now().Add(time.Hour)}, nil
}

func TestOperatorAuthenticationDatabaseOutageReachesFinalHTTPReporter(t *testing.T) {
	store, err := db.Open(config.Database{
		Driver: "postgres",
		DSN:    "postgres://paperboat:paperboat@127.0.0.1:1/operator_auth_test?sslmode=disable",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	service := &operatorauth.Service{Store: store}
	opts := Options{OperatorAuth: service}
	mux := http.NewServeMux()
	registerOperatorAuthentication(mux, opts)
	mux.Handle("GET /v1/operator/protected", requireOperator(opts, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})))

	invalidRequest, invalidLogs, _ := diagnosticRequest("/v1/operator/me")
	invalidResponse := httptest.NewRecorder()
	mux.ServeHTTP(invalidResponse, invalidRequest)
	if invalidResponse.Code != http.StatusUnauthorized {
		t.Fatalf("invalid session status = %d, want 401: %s", invalidResponse.Code, invalidResponse.Body.String())
	}
	if invalidLogs.Len() != 0 {
		t.Fatalf("expected credential rejection emitted an operational event: %s", invalidLogs.String())
	}

	const sessionCanary = "PRIVATE_SESSION_CANARY"
	cases := []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/v1/operator/me"},
		{method: http.MethodPost, path: "/v1/operator/logout"},
		{method: http.MethodGet, path: "/v1/operator/protected"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			request, logs, reference := diagnosticRequest(tc.path)
			request.Method = tc.method
			request.AddCookie(&http.Cookie{Name: operatorSessionCookie, Value: sessionCanary})
			if tc.path == "/v1/operator/logout" {
				request.Header.Set("X-CSRF-Token", "PRIVATE_CSRF_CANARY")
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503: %s", response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), sessionCanary) || strings.Contains(response.Body.String(), "closed pool") {
				t.Fatalf("public error exposed private or driver text: %s", response.Body.String())
			}

			var event map[string]any
			if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
				t.Fatalf("expected exactly one structured fault event, got %q: %v", logs.String(), err)
			}
			if event["code"] != "operator_unavailable" || event["stage"] != "http_handler" || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" {
				t.Fatalf("fault event lacks the final owner identity: %#v", event)
			}
			if status, ok := event["http_status"].(float64); !ok || status != http.StatusServiceUnavailable {
				t.Fatalf("fault event status = %#v, want 503", event["http_status"])
			}
			// The fault event names the driver's cause; the public response, checked above, does not.
			message, _ := event["error_message"].(string)
			if event["error_type"] == "" || !strings.Contains(message, "closed pool") {
				t.Fatalf("fault event lost its cause: %s", logs.String())
			}
			if strings.Contains(logs.String(), sessionCanary) || strings.Contains(logs.String(), "PRIVATE_CSRF_CANARY") {
				t.Fatalf("fault event exposed private text: %s", logs.String())
			}
		})
	}
}

func TestOperatorInfrastructureErrorRequiresPureDomainCause(t *testing.T) {
	pureCases := []struct {
		err    error
		status int
	}{
		{err: operatorinfra.ErrInvalid, status: http.StatusBadRequest},
		{err: operatorinfra.ErrForbidden, status: http.StatusForbidden},
		{err: operatorinfra.ErrNotFound, status: http.StatusNotFound},
		{err: operatorinfra.ErrConflict, status: http.StatusConflict},
	}
	for _, tc := range pureCases {
		request, logs, _ := diagnosticRequest("/v1/admin/nodes/node_test/update")
		response := httptest.NewRecorder()
		operatorInfrastructureError(response, request, tc.err)
		if response.Code != tc.status {
			t.Errorf("pure %v status = %d, want %d", tc.err, response.Code, tc.status)
		}
		if logs.Len() != 0 {
			t.Errorf("pure expected response logged as an operational fault: %s", logs.String())
		}
	}

	request, logs, reference := diagnosticRequest("/v1/admin/nodes/node_test/update")
	response := httptest.NewRecorder()
	operatorInfrastructureError(response, request, errors.Join(operatorinfra.ErrConflict, syscall.EIO))
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("mixed failure status = %d, want 503: %s", response.Code, response.Body.String())
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatalf("expected exactly one structured fault event, got %q: %v", logs.String(), err)
	}
	if event["code"] != "infrastructure_unavailable" || event["stage"] != "http_handler" || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" {
		t.Fatalf("fault event lacks the final owner identity: %#v", event)
	}
	if errno, ok := event["errno"].(float64); !ok || errno != float64(syscall.EIO) {
		t.Fatalf("fault event errno = %#v, want EIO", event["errno"])
	}
}

func TestOperatorInfrastructureClosedStoreReachesFinalReporter(t *testing.T) {
	store, err := db.Open(config.Database{
		Driver: "postgres",
		DSN:    "postgres://paperboat:paperboat@127.0.0.1:1/operator_infra_test?sslmode=disable",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	service := operatorinfra.NewService(store, "local-infrastructure-test-key")
	_, cause := service.ListRegions(context.Background(), "operator_test", "", 10)
	if cause == nil {
		t.Fatal("closed store unexpectedly completed infrastructure listing")
	}

	request, logs, reference := diagnosticRequest("/v1/admin/regions")
	response := httptest.NewRecorder()
	operatorInfrastructureError(response, request, cause)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("closed store status = %d, want 503: %s", response.Code, response.Body.String())
	}
	if strings.Contains(response.Body.String(), "closed pool") {
		t.Fatalf("public infrastructure response exposed driver text: %s", response.Body.String())
	}
	var event map[string]any
	if err := json.Unmarshal(logs.Bytes(), &event); err != nil {
		t.Fatalf("expected exactly one structured fault event, got %q: %v", logs.String(), err)
	}
	if event["code"] != "infrastructure_unavailable" || event["stage"] != "http_handler" || event["support_reference"] != reference || event["correlation_id"] != "correlation_fault_01" || event["error_type"] == "" {
		t.Fatalf("closed store event lost failure identity or cause: %#v", event)
	}
}

func TestOperatorConnectedAuthenticationDisclosureAndRevocation(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err = db.Migrate(ctx, store); err != nil {
		t.Fatal(err)
	}
	subject := "workos_" + supportreport.NewReference()
	service := auth.NewService(store, audit.NewWriter(store), passkeyVerifier{subject}, []string{"test-cookie-key"}, false, "http://localhost:3000")
	user, session, err := service.VerifyCallback(ctx, auth.CallbackInput{Code: "login"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		store.Pool().Exec(ctx, `DELETE FROM audit_events WHERE actor_user_id=$1`, user.ID)
		store.Pool().Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, user.ID)
		store.Pool().Exec(ctx, `DELETE FROM user_identities WHERE user_id=$1`, user.ID)
		store.Pool().Exec(ctx, `DELETE FROM users WHERE id=$1`, user.ID)
	}()
	if _, err = store.Pool().Exec(ctx, `UPDATE users SET role='admin' WHERE id=$1`, user.ID); err != nil {
		t.Fatal(err)
	}
	operatorEmail := "operator-" + supportreport.NewReference() + "@example.test"
	operatorService := &operatorauth.Service{Store: store, BootstrapEmail: operatorEmail, SecretKey: "operator-test-encryption-key"}
	operatorPassword := "operator test password for connected flow"
	var operatorID, operatorCSRF string
	defer func() {
		if operatorID == "" {
			return
		}
		store.Pool().Exec(ctx, `DELETE FROM audit_events WHERE actor_user_id=$1`, operatorID)
		store.Pool().Exec(ctx, `DELETE FROM operator_bootstrap WHERE operator_id=$1`, operatorID)
		store.Pool().Exec(ctx, `DELETE FROM operator_accounts WHERE id=$1`, operatorID)
	}()
	cookies := map[string]*http.Cookie{}
	record := httptest.NewRecorder()
	service.SetSessionCookies(record, session)
	for _, cookie := range record.Result().Cookies() {
		cookies[cookie.Name] = cookie
	}
	cfg := config.Default()
	cfg.Business = cfg.WithoutPlans().Business // the times of its logs are its admin's
	cfg.HTTP.AllowedOrigins = []string{"http://localhost:3000"}
	cfg.HTTP.BrowserLoginOrigin = "http://localhost:3000"
	cfg.HTTP.AdminOrigin = "http://localhost:3200"
	infrastructureService := operatorinfra.NewService(store, strings.Repeat("infra-test-key", 3))
	store.SetEncryptionKey("operator-test-encryption-key")
	fake := smtpmailtest.Start(t, false, nil)
	mails := &transactionalmail.Service{DB: store, Policy: config.TransactionalMail{ConsoleOrigin: "https://console.example.test"},
		Deliver: func(ctx context.Context, server smtpmail.Server, message smtpmail.Message) (string, error) {
			server.Dial, server.RootCAs = fake.Dial, fake.Roots
			return server.Send(ctx, message)
		}}
	files, _ := filestoragetest.New(t, store)
	router := NewRouter(Options{Mail: mails, SettingsStore: store, FileStorage: files, OperatorInfrastructure: infrastructureService, Config: cfg, Auth: service, OperatorAuth: operatorService, Operator: operator.NewService(store), OperatorActions: operatoractions.NewService(store), OperatorAudit: audit.NewWriter(store), Selfhost: &SelfhostHandlers{Service: selfhost.New(store, strings.Repeat("k", 32))}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	request := func(method, path, body string, csrf bool, extra ...map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", "http://localhost:3200")
		r.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			r.AddCookie(cookie)
		}
		if csrf {
			r.Header.Set("X-CSRF-Token", operatorCSRF)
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
	path := "/v1/admin/accounts/" + user.ID
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatalf("ordinary login elevated: %d %s", r.Code, r.Body.String())
	}
	withoutToken, _ := json.Marshal(map[string]string{"email": operatorEmail, "password": operatorPassword, "name": "Root"})
	if r := request("POST", "/v1/operator/setup", string(withoutToken), false); r.Code != 400 {
		t.Fatalf("operator setup with only the configured email: %d %s", r.Code, r.Body.String())
	}
	setupToken, err := operatorService.SetupToken()
	if err != nil {
		t.Fatal(err)
	}
	credentials, _ := json.Marshal(map[string]string{"email": operatorEmail, "token": setupToken, "password": operatorPassword, "name": "Root"})
	if r := request("POST", "/v1/operator/setup", string(credentials), false); r.Code != 200 {
		t.Fatalf("operator setup: %d %s", r.Code, r.Body.String())
	} else {
		var result struct {
			Data struct {
				CSRFToken string `json:"csrf_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || result.Data.CSRFToken == "" {
			t.Fatalf("operator setup response: %v", err)
		}
		operatorCSRF = result.Data.CSRFToken
	}
	// The password step leaves a pending session: no admin data until the second factor is enrolled and proven.
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatalf("a pending operator session read admin data: %d %s", r.Code, r.Body.String())
	}
	var enrolment struct {
		Data struct {
			Secret string `json:"secret"`
		} `json:"data"`
	}
	if r := request("POST", "/v1/operator/mfa/enroll", "", true); r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &enrolment) != nil || enrolment.Data.Secret == "" {
		t.Fatalf("mfa enroll: %d %s", r.Code, r.Body.String())
	}
	if r := request("POST", "/v1/operator/mfa/enroll/confirm", `{"code":"000000"}`, true); r.Code != 401 || !strings.Contains(r.Body.String(), "invalid_code") {
		t.Fatalf("a wrong enrolment code: %d %s", r.Code, r.Body.String())
	}
	code, err := totpCodeForTest(enrolment.Data.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var full struct {
		Data struct {
			CSRFToken string `json:"csrf_token"`
		} `json:"data"`
	}
	if r := request("POST", "/v1/operator/mfa/enroll/confirm", `{"code":"`+code+`"}`, true); r.Code != 200 || !strings.Contains(r.Body.String(), "recovery_codes") || json.Unmarshal(r.Body.Bytes(), &full) != nil {
		t.Fatalf("mfa confirm: %d %s", r.Code, r.Body.String())
	}
	operatorCSRF = full.Data.CSRFToken
	account, err := operatorService.Authenticate(ctx, cookies[operatorSessionCookie].Value, operatorCSRF, true)
	if err != nil {
		t.Fatal(err)
	}
	operatorID = account.ID
	if r := request("POST", "/v1/operator/setup", string(credentials), false); r.Code != 409 {
		t.Fatalf("bootstrap reused: %d", r.Code)
	}
	if r := request("POST", "/v1/operator/logout", "{}", false); r.Code != 403 {
		t.Fatalf("operator logout accepted without CSRF: %d", r.Code)
	}
	if r := request("GET", "/v1/operator/me", "", false); r.Code != 200 || !strings.Contains(r.Body.String(), `"features":[]`) {
		t.Fatalf("a server someone runs themselves offers what only ours has: %d %s", r.Code, r.Body.String())
	}
	if r := request("GET", path, "", false); r.Code != 200 || !strings.Contains(r.Body.String(), "staff@example.test") {
		t.Fatalf("audited read: %d %s", r.Code, r.Body.String())
	}

	for _, path := range []string{"/v1/admin/support?account=" + user.ID, "/v1/admin/overview", "/v1/admin/search?q=nobody", "/v1/admin/blocks", "/v1/admin/teams"} {
		if response := request("GET", path, "", false); response.Code != 200 {
			t.Fatalf("connected operator evidence %s: %d %s", path, response.Code, response.Body.String())
		}
	}

	testOperatorMail(t, store, request, fake, operatorID, operatorEmail)
	testOperatorAnalytics(t, store, request, operatorID)
	testOperatorBackupPlan(t, store, request, operatorID)
	testOperatorFileStorage(t, store, request, operatorID, files)
	testOperatorLinks(t, store, request, operatorID)
	testOperatorLogDays(t, store, request, operatorID)

	regionID := "r" + strings.ReplaceAll(user.ID, "_", "-")
	nodeID := "node_" + strings.ReplaceAll(user.ID, "-", "_")
	defer func() {
		store.Pool().Exec(ctx, `DELETE FROM operator_infrastructure_operations WHERE actor_user_id=$1`, operatorID)
		store.Pool().Exec(ctx, `DELETE FROM selfhost_installations WHERE node_id=$1`, nodeID)
		store.Pool().Exec(ctx, `DELETE FROM selfhost_servers WHERE server_id=$1`, "srv_"+nodeID)
		store.Pool().Exec(ctx, `DELETE FROM control_tunnel_nodes WHERE id=$1`, nodeID)
		store.Pool().Exec(ctx, `DELETE FROM operator_regions WHERE id=$1`, regionID)
	}()
	regionPath := "/v1/admin/regions/" + regionID + "/create"
	if response := request("POST", regionPath, `{"revision":0,"display_name":"Test region"}`, true); response.Code != 400 {
		t.Fatalf("unconfirmed region creation %d", response.Code)
	}
	infraHeaders := map[string]string{"Operator-Target": regionID, "Operator-Reason": "http-case", "Idempotency-Key": "region-" + user.ID}
	if response := request("POST", regionPath, `{"revision":0,"display_name":"Test region"}`, true, infraHeaders); response.Code != 200 {
		t.Fatalf("region creation %d %s", response.Code, response.Body.String())
	}
	// A managed node is a global pbh installation in the region; there is no operator enrolment.
	if _, err = store.Pool().Exec(ctx, `INSERT INTO control_tunnel_nodes(id,edge_pool,protocol_version,process_epoch,endpoint_host,endpoint_tcp_port,endpoint_quic_port,carrier_endpoint_host,carrier_endpoint_tcp_port,carrier_endpoint_quic_port,state,ready,region,failure_domain,roles,transports,capacity_observed_at,registry_expires_at) VALUES($1,$2,'1.0','epoch','relay.example.test',443,444,'relay.example.test',443,444,'registered',false,$2,'rack-a',ARRAY['relay'],ARRAY['derp_quic','derp_wss'],now(),now())`, nodeID, regionID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool().Exec(ctx, `INSERT INTO selfhost_installations(id,node_id,installation_public_key,runtime_hash,runtime_ciphertext,name,capability,scope_kind,scope_id,claim_id,claim_complete) VALUES($1,$1,decode(md5($1)||md5($1),'hex'),decode(md5($1)||md5($1),'hex'),'\x00','managed fixture','relay','global','global',$1,true)`, nodeID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool().Exec(ctx, `INSERT INTO selfhost_servers(server_id,scope_kind,scope_id,slug,name,region,address) VALUES($1,'global','global',rtrim(left($2::text,40),'-'),'managed fixture',$2::text,'93.184.216.35')`, "srv_"+nodeID, regionID); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE selfhost_installations SET server_id=$2 WHERE id=$1`, nodeID, "srv_"+nodeID); err != nil {
		t.Fatal(err)
	}
	// Ours are one list, a customer's are part of their record: the first cannot be asked for the second.
	for path, want := range map[string]int{"/v1/admin/selfhost/servers?limit=200": 200, "/v1/admin/selfhost/servers?scope_kind=account&scope_id=" + user.ID: 400,
		"/v1/admin/accounts/" + user.ID + "/servers?limit=5": 200, "/v1/admin/teams/team_none/servers": 200} {
		listed := request("GET", path, "", false)
		if ours := strings.Contains(listed.Body.String(), nodeID); listed.Code != want || ours != (path == "/v1/admin/selfhost/servers?limit=200") {
			t.Fatalf("%s: %d %s", path, listed.Code, listed.Body.String())
		}
	}
	if rejected := request("PATCH", "/v1/admin/selfhost/servers/srv_"+nodeID, `{"id":"other-id"}`, true); rejected.Code != 400 {
		t.Fatalf("changing a node's ID was not rejected: %d %s", rejected.Code, rejected.Body.String())
	}
	if listed := request("GET", "/v1/admin/nodes", "", false); listed.Code != 200 || !strings.Contains(listed.Body.String(), nodeID) || strings.Contains(listed.Body.String(), "credential") {
		t.Fatal("node list", listed.Code, listed.Body.String())
	}
	infraHeaders["Operator-Target"] = regionID
	infraHeaders["Idempotency-Key"] = "region-disable-" + user.ID
	if response := request("POST", "/v1/admin/regions/"+regionID+"/disable", `{"revision":1}`, true, infraHeaders); response.Code != 200 {
		t.Fatalf("disable region %d %s", response.Code, response.Body.String())
	}

	testOperatorRegionDelete(t, store, request, operatorID, user.ID, regionID, nodeID)

	target := user.ID + "_target"
	if _, err = store.Pool().Exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$2,'active')`, target, target+"@example.test"); err != nil {
		t.Fatal(err)
	}
	defer func() {
		store.Pool().Exec(ctx, `DELETE FROM operator_actions WHERE actor_user_id=$1`, operatorID)
		store.Pool().Exec(ctx, `DELETE FROM users WHERE id=$1`, target)
	}()
	banPath := "/v1/admin/accounts/" + target + "/ban"
	if r := request("POST", banPath, `{"revision":1}`, true); r.Code != 400 {
		t.Fatalf("unconfirmed ban accepted: %d %s", r.Code, r.Body.String())
	}
	headers := map[string]string{"Operator-Target": target, "Operator-Reason": "case_http", "Idempotency-Key": "http-ban-" + target}
	ban := request("POST", banPath, `{"revision":1}`, true, headers)
	if ban.Code != 200 {
		t.Fatalf("connected ban: %d %s", ban.Code, ban.Body.String())
	}
	if replay := request("POST", banPath, `{"revision":1}`, true, headers); replay.Code != 200 || replay.Body.String() != ban.Body.String() {
		t.Fatalf("connected replay: %d %s", replay.Code, replay.Body.String())
	}
	var state string
	if err = store.Pool().QueryRow(ctx, `SELECT status FROM users WHERE id=$1`, target).Scan(&state); err != nil || state != "suspended" {
		t.Fatal("ban not persisted", state, err)
	}
	headers["Idempotency-Key"] = "http-unban-" + target
	if r := request("POST", "/v1/admin/accounts/"+target+"/unban", `{"revision":2}`, true, headers); r.Code != 200 {
		t.Fatalf("connected unban: %d %s", r.Code, r.Body.String())
	}
	var n int
	if err = store.Pool().QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE actor_user_id=$1 AND event_type='customer_record.opened' AND resource_id=$2`, operatorID, user.ID).Scan(&n); err != nil || n != 1 {
		t.Fatal("read audit missing", err, n)
	}
	// Several server machines are server/ee's: the core has none of its routes, whoever asks.
	if r := request("GET", "/v1/admin/server-nodes", "", false); r.Code != 404 {
		t.Fatalf("the core lists server nodes: %d %s", r.Code, r.Body.String())
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE operator_sessions SET expires_at=now()-interval '1 second' WHERE operator_id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	if r := request("GET", path, "", false); r.Code != 403 || strings.Contains(r.Body.String(), "staff@example.test") {
		t.Fatal("expired operator session disclosed data")
	}
	badCredentials, _ := json.Marshal(map[string]string{"email": operatorEmail, "password": "wrong operator password"})
	if r := request("POST", "/v1/operator/login", string(badCredentials), false); r.Code != 401 {
		t.Fatalf("bad password accepted: %d", r.Code)
	}
	login, _ := json.Marshal(map[string]string{"email": operatorEmail, "password": operatorPassword})
	if r := request("POST", "/v1/operator/login", string(login), false); r.Code != 200 {
		t.Fatalf("operator login: %d %s", r.Code, r.Body.String())
	} else {
		var result struct {
			Data struct {
				CSRFToken string `json:"csrf_token"`
			} `json:"data"`
		}
		if err := json.Unmarshal(r.Body.Bytes(), &result); err != nil || result.Data.CSRFToken == "" {
			t.Fatalf("operator login response: %v", err)
		}
		operatorCSRF = result.Data.CSRFToken
	}
	// Signing in again is pending until the code is given. The enrolment used this step's code, so the next step's
	// (inside the allowed skew) is the one a real authenticator would show next.
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatalf("a password-only login read admin data: %d", r.Code)
	}
	next, err := totpCodeForTest(enrolment.Data.Secret, time.Now().Add(30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if r := request("POST", "/v1/operator/mfa/verify", `{"code":"`+next+`"}`, true); r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &full) != nil {
		t.Fatalf("mfa verify: %d %s", r.Code, r.Body.String())
	}
	operatorCSRF = full.Data.CSRFToken
	if r := request("GET", path, "", false); r.Code != 200 {
		t.Fatalf("operator login did not restore access: %d %s", r.Code, r.Body.String())
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatal("role change did not revoke account-read authority")
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	if r := request("GET", path, "", false); r.Code != 200 {
		t.Fatal("restored role was not honored")
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE operator_accounts SET status='disabled' WHERE id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatal("operator account revocation ignored")
	}
	if _, err = store.Pool().Exec(ctx, `UPDATE operator_accounts SET status='active' WHERE id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	if r := request("POST", "/v1/operator/logout", "{}", true); r.Code != 200 {
		t.Fatalf("operator logout: %d %s", r.Code, r.Body.String())
	}
	if r := request("POST", "/v1/operator/logout", "{}", true); r.Code != 200 {
		t.Fatalf("signing out of a session that already ended: %d %s", r.Code, r.Body.String())
	}
	if r := request("GET", path, "", false); r.Code != 403 {
		t.Fatal("logged-out operator session retained access")
	}
}
