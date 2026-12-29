package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/analytics"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/links"
	"github.com/pinksaucepasta/paperboat/shared/installation"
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

// testOperatorAnalytics: the personal key never comes back, belongs to its PostHog, and both halves hold at once.
func testOperatorAnalytics(t *testing.T, store *db.DB,
	request func(string, string, string, bool, ...map[string]string) *httptest.ResponseRecorder, operatorID string,
) {
	t.Helper()
	const path = "/v1/admin/settings/analytics"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM installation_settings WHERE name='analytics'`)
	defer exec(`DELETE FROM installation_settings WHERE name='analytics'`)
	headers := map[string]string{"Operator-Target": "analytics", "Idempotency-Key": "analytics-test"}
	call := func(method, body string, code int, want string) {
		t.Helper()
		r := request(method, path, body, method != http.MethodGet, headers)
		if r.Code != code || !strings.Contains(r.Body.String(), want) || strings.Contains(r.Body.String(), "phx_") {
			t.Fatalf("%s %s = %d %s, want %d with %s", method, body, r.Code, r.Body.String(), code, want)
		}
	}
	key := func() string {
		cfg, err := analytics.Query(t.Context(), store)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Host + " " + cfg.ProjectID + " " + cfg.Key
	}
	const events = `"events_host":"https://in.example.test","events_key":"phc_1"`
	exec(`UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID)
	call("GET", "", 403, `"forbidden"`)
	call("PUT", `{`+events+`}`, 403, `"forbidden"`)
	call("DELETE", "", 403, `"forbidden"`)
	exec(`UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID)

	for body, want := range map[string]string{
		`{}`: "or both",
		`{"events_host":"http://in.example.test","events_key":"phc_1"}`:                   "events go to must be like https",
		`{"events_host":"https://in.example.test"}`:                                       "project API key",
		`{"events_key":"phc_1","host":"https://ph.example.test","project_id":"1"}`:        "events go to must be like https",
		`{"host":"https://u:p@ph.example.test","project_id":"1","personal_key":"phx_1"}`:  "PostHog address must be like https",
		`{"host":"https://ph.example.test/api","project_id":"1","personal_key":"phx_1"}`:  "PostHog address must be like https",
		`{"host":"https://ph.example.test","project_id":"1/../2","personal_key":"phx_1"}`: "must be a number",
		`{"host":"https://ph.example.test","project_id":"1","personal_key":"bad key"}`:    "cannot be used",
		`{"host":["https://ph.example.test"]}`:                                            "each as text",
	} {
		call("PUT", body, 400, want)
	}
	call("PUT", `{"host":"https://ph.example.test","project_id":"1"}`, 409, `"analytics_key_needed"`)
	call("PUT", `{`+events+`,"host":"https://ph.example.test","project_id":"1","personal_key":"phx_1"}`, 200, `"events_key":"phc_1"`)
	call("GET", "", 200, `"project_id":"1"`)
	call("PUT", `{`+events+`,"host":"https://ph.example.test","project_id":"@current"}`, 200, `"@current"`)
	if got := key(); got != "https://ph.example.test @current phx_1" {
		t.Fatalf("the stored key is not kept: %q", got)
	}
	call("PUT", `{"host":"https://other.example.test","project_id":"1"}`, 409, `"analytics_key_needed"`)
	call("PUT", `{`+events+`}`, 200, `"host":""`)
	call("PUT", `{"host":"https://ph.example.test","project_id":"1"}`, 409, `"analytics_key_needed"`) // it went with its PostHog
	call("DELETE", "", 204, "")
	call("GET", "", 200, `"events_host":""`)
	var leaked int
	if err := store.Pool().QueryRow(t.Context(), `SELECT count(*) FROM audit_events WHERE event_type LIKE 'analytics.%' AND row_to_json(audit_events)::text ~ 'ph[cx]_1'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("%d audit entries have a key (%v)", leaked, err)
	}
}

// testOperatorBackupPlan: what pbh cannot run is refused, a shorter time needs a word, and the row is the one pbh reads.
func testOperatorBackupPlan(t *testing.T, store *db.DB,
	request func(string, string, string, bool, ...map[string]string) *httptest.ResponseRecorder, operatorID string,
) {
	t.Helper()
	const path = "/v1/admin/settings/backups"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const machine = `DELETE FROM installation_machines WHERE machine_id='machine_backup_plan'`
	exec(`DELETE FROM installation_settings WHERE name='backups'`)
	exec(machine)
	defer exec(machine)
	defer exec(`DELETE FROM installation_settings WHERE name='backups'`)
	headers := map[string]string{"Operator-Target": "backup-plan", "Idempotency-Key": "backup-plan-test"}
	call := func(method, body string, code int, want string) {
		t.Helper()
		if r := request(method, path, body, method != http.MethodGet, headers); r.Code != code || !strings.Contains(r.Body.String(), want) {
			t.Fatalf("%s %s = %d %s, want %d with %s", method, body, r.Code, r.Body.String(), code, want)
		}
	}
	exec(`UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID)
	call("GET", "", 403, `"forbidden"`)
	call("PUT", `{"schedule":"0 * * * *","any_second":true,"keep_days":28}`, 403, `"forbidden"`)
	exec(`UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID)

	call("GET", "", 200, `"schedule":"0 1 * * *","any_second":false,"keep_days":14`)
	exec(`INSERT INTO installation_machines(machine_id,name,parts,public_key) VALUES('machine_backup_plan','db',ARRAY['database'],decode(md5(random()::text)||md5(random()::text),'hex'))`)
	call("GET", "", 200, `"state":"off"`)
	exec(`UPDATE installation_machines SET report='{"backup":{"checked_at":"2026-12-30T00:00:00Z"}}' WHERE machine_id='machine_backup_plan'`)
	call("GET", "", 200, `"state":"on"`)
	for body, want := range map[string]string{
		`{"schedule":"daily","any_second":false,"keep_days":14}`:                       "five cron fields",
		`{"schedule":"* * * * * root x","any_second":false,"keep_days":14}`:            "five cron fields",
		`{"schedule":"0 1 * * *\n* * * * * root x","any_second":false,"keep_days":14}`: "five cron fields",
		`{"schedule":"0 0 30 2 *","any_second":false,"keep_days":14}`:                  "never runs",
		`{"schedule":"0 0 1 1 *","any_second":false,"keep_days":14}`:                   "at least once a month",
		`{"schedule":"0 1 * * *","any_second":false}`:                                  "1 to 3650 days",
		`{"schedule":7}`: "as a whole number",
	} {
		call("PUT", body, 400, want)
	}
	call("PUT", `{"schedule":"0 */6 * * *","any_second":true,"keep_days":28}`, 200, `"schedule":"0 */6 * * *"`)
	call("PUT", `{"schedule":"0 */6 * * *","any_second":true,"keep_days":7}`, 409, `"backups_deleted"`)
	call("PUT", `{"schedule":"0 */6 * * *","any_second":true,"keep_days":7,"delete_older":true}`, 200, `"keep_days":7`)
	var raw string // exactly what pbh asks the database for (helper/internal/database planned)
	if err := store.Pool().QueryRow(t.Context(), `SELECT value::text FROM paperboat.installation_settings WHERE name=$1`, installation.BackupPlanSetting).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plan installation.BackupPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil || plan != (installation.BackupPlan{Schedule: "0 */6 * * *", AnySecond: true, KeepDays: 7}) {
		t.Fatalf("pbh reads %s (%v)", raw, err)
	}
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
