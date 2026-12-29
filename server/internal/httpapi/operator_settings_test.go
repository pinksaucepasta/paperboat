package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
)

// testOperatorLogDays: only an admin changes how long logs are kept, a wrong time is refused with its reason, and a shorter
// one only takes effect when the admin says that older entries may go.
func testOperatorLogDays(t *testing.T, store *db.DB,
	request func(string, string, string, bool, ...map[string]string) *httptest.ResponseRecorder, operatorID string,
) {
	t.Helper()
	const path = "/v1/admin/settings/logs"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM installation_settings WHERE name='log_days'`)
	defer exec(`DELETE FROM installation_settings WHERE name='log_days'`)
	headers := map[string]string{"Operator-Target": "log-days", "Idempotency-Key": "log-days-test"}
	call := func(method, body string, code int, want string) {
		t.Helper()
		if r := request(method, path, body, method != http.MethodGet, headers); r.Code != code || !strings.Contains(r.Body.String(), want) {
			t.Fatalf("%s %s = %d %s, want %d with %s", method, body, r.Code, r.Body.String(), code, want)
		}
	}
	exec(`UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID)
	call("GET", "", 403, `"forbidden"`)
	call("PUT", `{"audit_days":400,"network_days":90}`, 403, `"forbidden"`)
	exec(`UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID)

	call("GET", "", 200, `"audit_days":365,"network_days":90`)
	call("PUT", `{"audit_days":29,"network_days":9}`, 400, "30 to 3650 days")
	call("PUT", `{"audit_days":400,"network_days":0}`, 400, "1 to 3650 days")
	call("PUT", `{"audit_days":60,"network_days":61}`, 400, "longer than the audit log")
	call("PUT", `{"audit_days":"many"}`, 400, "whole numbers")
	call("PUT", `{"audit_days":400,"network_days":90}`, 200, `"audit_days":400`)
	call("PUT", `{"audit_days":400,"network_days":30}`, 409, `"log_days_deletes"`)
	call("GET", "", 200, `"network_days":90`)
	call("PUT", `{"audit_days":400,"network_days":30,"delete_older":true}`, 200, `"network_days":30`)
	call("GET", "", 200, `"audit_days":400,"network_days":30`)
}

// testOperatorLinks: only an admin changes the links, a wrong one is refused with its reason, and what is saved is what the
// next answer to everybody has, without a restart.
func testOperatorLinks(t *testing.T, store *db.DB,
	request func(string, string, string, bool, ...map[string]string) *httptest.ResponseRecorder, operatorID string,
) {
	t.Helper()
	const path = "/v1/admin/settings/links"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM installation_settings WHERE name='links'`)
	defer exec(`DELETE FROM installation_settings WHERE name='links'`)
	headers := map[string]string{"Operator-Target": "links", "Idempotency-Key": "links-test"}
	call := func(method, body string, code int, want string) {
		t.Helper()
		if r := request(method, path, body, method != http.MethodGet, headers); r.Code != code || !strings.Contains(r.Body.String(), want) {
			t.Fatalf("%s %s = %d %s, want %d with %s", method, body, r.Code, r.Body.String(), code, want)
		}
	}
	published := func() string {
		w := httptest.NewRecorder()
		cfg := config.Default()
		cfg.LocalAccessBaseDomain, cfg.RuntimeBaseDomain = "local.example.test", "runtime.example.test"
		cfg.ReleaseBaseURL, cfg.HTTP.BrowserLoginOrigin = "https://get.example.test", "https://console.example.test"
		clientConfiguration(Options{Config: cfg, SettingsStore: store}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/client-configuration", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("client configuration = %d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	const good = `{"support_email":"help@example.test","privacy_url":"https://site.example.test/privacy","status_url":"https://status.example.test"}`
	exec(`UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID)
	call("GET", "", 403, `"forbidden"`)
	call("PUT", good, 403, `"forbidden"`)
	exec(`UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID)

	call("GET", "", 200, `"support_email":""`)
	if out := published(); strings.Contains(out, "support_email") || strings.Contains(out, "privacy_url") || strings.Contains(out, "status_url") {
		t.Fatalf("nothing is set, but it publishes %s", out)
	}
	for _, bad := range []string{"not an address", "Help <help@example.test>", "a@b.test, c@d.test", "a@example.test?bcc=x@y.test"} {
		call("PUT", `{"support_email":"`+bad+`","privacy_url":"","status_url":""}`, 400, "one email address")
	}
	for _, bad := range []string{"not-a-url", "http://site.example.test/", "https://user:pass@site.example.test/", "https:///privacy", "javascript:alert(1)"} {
		call("PUT", `{"support_email":"","privacy_url":"`+bad+`","status_url":""}`, 400, "privacy policy must start with https")
		call("PUT", `{"support_email":"","privacy_url":"","status_url":"`+bad+`"}`, 400, "status page must start with https")
	}
	call("PUT", good, 200, `"help@example.test"`)
	if out := published(); !strings.Contains(out, `"support_email":"help@example.test","privacy_url":"https://site.example.test/privacy","status_url":"https://status.example.test"`) {
		t.Fatalf("after the change it publishes %s", out)
	}
	if _, err := links.Save(t.Context(), store, true, operatorID, links.Links{SupportEmail: "help@example.test"}); err == nil || !strings.Contains(err.Error(), "privacy policy cannot be empty") {
		t.Fatalf("a server with plans went without a privacy policy: %v", err)
	}
	call("PUT", `{"support_email":"","privacy_url":"","status_url":""}`, 200, `"support_email":""`)
}
