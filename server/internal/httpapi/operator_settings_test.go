package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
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
