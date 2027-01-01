package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/diagnosticuploads"
	"github.com/pinksaucepasta/paperboat/server/internal/operator"
	"github.com/pinksaucepasta/paperboat/server/internal/operatorauth"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
)

func TestSupportConnectedReferenceAndRoleRevocation(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("requires isolated remote PostgreSQL")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	ctx := context.Background()
	if err = db.Migrate(ctx, database); err != nil {
		t.Fatal(err)
	}
	ref := supportreport.NewReference()
	owner := "usr_" + ref[3:]
	operatorID := "opr_" + strings.ReplaceAll(ref[len("support_"):], "-", "")
	operatorToken := supportreport.NewReference()
	operatorHash := sha256.Sum256([]byte(operatorToken))
	token := supportreport.NewReference()
	hash := sha256.Sum256([]byte(token))
	if _, err = database.Pool().Exec(ctx, `INSERT INTO users(id,workos_subject,primary_email,status,role) VALUES($1,$1,$2,'active','support')`, owner, owner+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err = database.Pool().Exec(ctx, `INSERT INTO sessions(id,user_id,session_hash,csrf_hash,expires_at,operator_authenticated_at) VALUES($1,$1,$2,'test',now()+interval '7 days',now())`, owner, hex.EncodeToString(hash[:])); err != nil {
		t.Fatal(err)
	}
	defer func() {
		database.Pool().Exec(ctx, `DELETE FROM support_report_occurrences WHERE support_reference=$1`, ref)
		database.Pool().Exec(ctx, `DELETE FROM support_report_groups WHERE owner_id=$1`, owner)
		database.Pool().Exec(ctx, `DELETE FROM audit_events WHERE actor_user_id=$1`, owner)
		database.Pool().Exec(ctx, `DELETE FROM sessions WHERE user_id=$1`, owner)
		database.Pool().Exec(ctx, `DELETE FROM users WHERE id=$1`, owner)
	}()
	if _, err = database.Pool().Exec(ctx, `INSERT INTO operator_accounts(id,email,password_hash,role,status) VALUES($1,$2,'fixture-not-used-for-login','support','active')`, operatorID, operatorID+"@example.test"); err != nil {
		t.Fatal(err)
	}
	if _, err = database.Pool().Exec(ctx, `INSERT INTO operator_sessions(token_hash,operator_id,csrf_hash,expires_at) VALUES($1,$2,$1,now()+interval '1 hour')`, operatorHash[:], operatorID); err != nil {
		t.Fatal(err)
	}
	defer func() {
		database.Pool().Exec(ctx, `DELETE FROM audit_events WHERE actor_user_id=$1`, operatorID)
		database.Pool().Exec(ctx, `DELETE FROM operator_accounts WHERE id=$1`, operatorID)
	}()
	store, _ := supportreport.NewSQLStore(database)
	service, _ := supportreport.New(store, supportreport.Config{})
	runctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { service.Run(runctx); close(done) }()
	defer func() { cancel(); <-done }()
	accounts := auth.NewService(database, audit.NewWriter(database), nil, []string{"test-key"}, false)
	cfg := config.Default()
	cfg.HTTP.RequestTimeout = time.Second
	failure := NewRouter(Options{Config: cfg, SupportReports: service, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), OverrideHandler: requireAuth(accounts, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, 500, "synthetic_failure", "The operation could not finish. Contact support with this reference.")
	}))})
	request := httptest.NewRequest("GET", "/v1/test", nil)
	request.Header.Set("Support-Reference", ref)
	request.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: token})
	response := httptest.NewRecorder()
	failure.ServeHTTP(response, request)
	if response.Code != 500 || response.Header().Get("Support-Reference") != ref || !strings.Contains(response.Body.String(), ref) {
		t.Fatal("operation reference lost")
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == auth.DevSessionCookieName {
			token = cookie.Value
		}
	}
	lookup := NewRouter(Options{Config: cfg, SupportReports: service, Auth: accounts, OperatorAuth: &operatorauth.Service{Store: database}, OperatorAudit: audit.NewWriter(database), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	customerRequest := httptest.NewRequest("GET", "/v1/admin/support/"+ref, nil)
	customerRequest.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: token})
	customerResponse := httptest.NewRecorder()
	lookup.ServeHTTP(customerResponse, customerRequest)
	if customerResponse.Code != http.StatusForbidden {
		t.Fatal("customer session obtained operator support authority")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		request = httptest.NewRequest("GET", "/v1/admin/support/"+ref, nil)
		request.AddCookie(&http.Cookie{Name: operatorSessionCookie, Value: operatorToken})
		response = httptest.NewRecorder()
		lookup.ServeHTTP(response, request)
		if response.Code != 200 {
			t.Fatalf("lookup failed: %d %s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "synthetic_failure") {
			if !strings.Contains(response.Body.String(), "support_integration_test.go") {
				t.Fatal("initiating code location missing", response.Body.String())
			}
			if !strings.Contains(response.Body.String(), `"group_occurrences":1`) || !strings.Contains(response.Body.String(), `"group_first_seen"`) || !strings.Contains(response.Body.String(), `"group_last_seen"`) {
				t.Fatal("failure group statistics missing", response.Body.String())
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("failure not persisted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	selfRequest := httptest.NewRequest("GET", "/v1/support/"+ref, nil)
	selfRequest.AddCookie(&http.Cookie{Name: auth.DevSessionCookieName, Value: token})
	selfResponse := httptest.NewRecorder()
	lookup.ServeHTTP(selfResponse, selfRequest)
	if selfResponse.Code != http.StatusOK || !strings.Contains(selfResponse.Body.String(), `"status":"recorded"`) || strings.Contains(selfResponse.Body.String(), "synthetic_failure") || strings.Contains(selfResponse.Body.String(), owner) || selfResponse.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("owner support lookup lost availability or disclosed internal evidence")
	}
	testSupportBundleDownload(t, database, service, accounts, cfg, owner, operatorID, operatorToken, token)
	if _, err = database.Pool().Exec(ctx, `UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID); err != nil {
		t.Fatal(err)
	}
	response = httptest.NewRecorder()
	lookup.ServeHTTP(response, request)
	if response.Code != 403 || strings.Contains(response.Body.String(), "synthetic_failure") {
		t.Fatal("revoked operator retained access")
	}
}

// An operator gets a link to the bundle and the log says so; a customer, another reference, an expired and an unfinished
// upload get none, and neither does anyone while the storage fails.
func testSupportBundleDownload(t *testing.T, database *db.DB, reports *supportreport.Service, accounts *auth.Service, cfg config.Config, owner, operatorID, operatorToken, customerToken string) {
	ctx := context.Background()
	cli := "cli_" + owner
	if _, err := database.Pool().Exec(ctx, `INSERT INTO cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at) VALUES($1,$2,$1,'Test','desktop','test',ARRAY['diagnostics:upload'],'active',now(),now())`, cli, owner); err != nil {
		t.Fatal(err)
	}
	defer database.Pool().Exec(ctx, `DELETE FROM cli_client_sessions WHERE id=$1`, cli)
	defer database.Pool().Exec(ctx, `DELETE FROM diagnostic_upload_intents WHERE user_id=$1`, owner)
	sent := func(state string, age time.Duration) string {
		reference := supportreport.NewReference()
		id := "diagnostic_" + reference[len("support_"):]
		created := time.Now().Add(-age)
		if _, err := database.Pool().Exec(ctx, `INSERT INTO diagnostic_upload_intents(id,user_id,cli_client_session_id,operation_key,request_hash,correlation_id,object_key,expected_bytes,sha256,categories,state,created_at,expires_at,retain_until,uploaded_at,object_etag)
 VALUES($1,$2,$3,$1,sha256('a'),$4,'diagnostics/'||$1||'/0123456789abcdef.zip',42,sha256('b'),ARRAY['manifest'],$5::text,$6::timestamptz,$6::timestamptz+interval '15 minutes',$7,CASE WHEN $5::text='uploaded' THEN $6::timestamptz END,CASE WHEN $5::text='uploaded' THEN 'etag' END)`,
			id, owner, cli, reference, state, created, created.Add(diagnosticuploads.Retention)); err != nil {
			t.Fatal(err)
		}
		return reference
	}
	repository, err := diagnosticuploads.NewSQLRepository(database, audit.NewWriter(database))
	if err != nil {
		t.Fatal(err)
	}
	objects := &diagnosticObjectsStub{}
	uploads, err := diagnosticuploads.New(repository, objects)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(Options{Config: cfg, SupportReports: reports, DiagnosticUploads: uploads, Operator: operator.NewService(database), Auth: accounts, OperatorAuth: &operatorauth.Service{Store: database}, OperatorAudit: audit.NewWriter(database), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	call := func(path, cookie, value string) *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", path, nil)
		request.AddCookie(&http.Cookie{Name: cookie, Value: value})
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		return response
	}
	get := func(path, cookie, value string) *httptest.ResponseRecorder {
		return call("/v1/admin/support/"+path, cookie, value)
	}
	finished := sent("uploaded", time.Hour)
	if r := get(finished, operatorSessionCookie, operatorToken); r.Code != 200 || !strings.Contains(r.Body.String(), `"diagnostic_bundle":{"state":"uploaded"`) || !strings.Contains(r.Body.String(), `"bytes":42`) {
		t.Fatalf("lookup of a bundle: %d %s", r.Code, r.Body.String())
	}
	if r := get(finished+"/bundle", auth.DevSessionCookieName, customerToken); r.Code != 403 {
		t.Fatalf("a customer's session downloads a bundle: %d %s", r.Code, r.Body.String())
	}
	for name, reference := range map[string]string{"another reference": supportreport.NewReference(), "expired": sent("uploaded", diagnosticuploads.Retention+time.Minute), "never finished": sent("pending", time.Minute)} {
		if r := get(reference+"/bundle", operatorSessionCookie, operatorToken); r.Code != 404 || !strings.Contains(r.Body.String(), "diagnostic_upload_not_found") {
			t.Fatalf("%s: %d %s", name, r.Code, r.Body.String())
		}
	}
	// The list has the finished upload only, and names what sent it.
	list := "/v1/admin/bug-reports?account=" + owner
	if r := call(list, operatorSessionCookie, operatorToken); r.Code != 200 || !strings.Contains(r.Body.String(), `"total":1,`) || !strings.Contains(r.Body.String(), finished) || !strings.Contains(r.Body.String(), `"app":false,"computer":"Test"`) || !strings.Contains(r.Body.String(), `"bytes":42`) {
		t.Fatalf("bug reports: %d %s", r.Code, r.Body.String())
	}
	if _, err := database.Pool().Exec(ctx, `UPDATE cli_client_sessions SET device_type='app' WHERE id=$1`, cli); err != nil {
		t.Fatal(err)
	}
	if r := call(list, operatorSessionCookie, operatorToken); !strings.Contains(r.Body.String(), `"app":true`) {
		t.Fatalf("a bug report of the app: %d %s", r.Code, r.Body.String())
	}
	if r := call(list, auth.DevSessionCookieName, customerToken); r.Code != 403 {
		t.Fatalf("a customer's session lists bug reports: %d %s", r.Code, r.Body.String())
	}
	objects.statErr = errors.New("storage down")
	if r := get(finished+"/bundle", operatorSessionCookie, operatorToken); r.Code != 503 || !strings.Contains(r.Body.String(), "diagnostic_upload_unavailable") {
		t.Fatalf("storage down: %d %s", r.Code, r.Body.String())
	}
	objects.statErr = nil
	if r := get(finished+"/bundle", operatorSessionCookie, operatorToken); r.Code != 200 || !strings.Contains(r.Body.String(), "https://objects.example.test/diagnostics/") {
		t.Fatalf("download: %d %s", r.Code, r.Body.String())
	}
	var events int
	if err := database.Pool().QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE actor_user_id=$1 AND event_type='diagnostic_bundle.downloaded' AND resource_id=$2 AND targets @> jsonb_build_array(jsonb_build_object('type','account','id',$3::text))`, operatorID, finished, owner).Scan(&events); err != nil || events != 1 {
		t.Fatalf("%d downloads in the audit log, want 1: %v", events, err)
	}
}
