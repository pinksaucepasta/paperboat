package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/smtpmail/smtpmailtest"
)

// The mail server is set, tested and removed by an admin alone, its password never comes back, and whoever asks whether
// this server sends mail gets the new answer at once.
func testOperatorMail(t *testing.T, store *db.DB,
	request func(string, string, string, bool, ...map[string]string) *httptest.ResponseRecorder,
	fake *smtpmailtest.Server, operatorID, operatorEmail string,
) {
	t.Helper()
	const path, password = "/v1/admin/settings/mail", "not-a-real-password"
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`DELETE FROM installation_settings WHERE name='mail_server'`)
	defer exec(`DELETE FROM installation_settings WHERE name='mail_server'`)
	headers := map[string]string{"Operator-Target": "mail-server", "Idempotency-Key": "mail-server-test"}
	call := func(method, path, body string, code int, want string) {
		t.Helper()
		change := method != http.MethodGet
		r := request(method, path, body, change, headers)
		if r.Code != code || !strings.Contains(r.Body.String(), want) || strings.Contains(r.Body.String(), password) {
			t.Fatalf("%s %s = %d %s, want %d with %s", method, path, r.Code, r.Body.String(), code, want)
		}
	}
	mail := func(mode string, feature bool) {
		t.Helper()
		call("GET", "/v1/admin/status", "", 200, `"mail_mode":"`+mode+`"`)
		if r := request("GET", "/v1/operator/me", "", false); strings.Contains(r.Body.String(), `"mail"`) != feature {
			t.Fatalf("features with mail %s: %s", mode, r.Body.String())
		}
	}
	input := func(host, password string) string {
		return `{"host":"` + host + `","port":587,"username":"boat","password":"` + password + `","sender":"Paperboat <boat@example.test>"}`
	}

	exec(`UPDATE operator_accounts SET role='operations' WHERE id=$1`, operatorID)
	for method, path := range map[string]string{"GET": path, "PUT": path, "DELETE": path, "POST": path + "/test"} {
		call(method, path, input(smtpmailtest.Host, password), 403, `"forbidden"`)
	}
	exec(`UPDATE operator_accounts SET role='admin' WHERE id=$1`, operatorID)

	mail("off", false)
	call("GET", path, "", 200, `"on":false`)
	call("POST", path+"/test", "", 409, `"mail_off"`)
	call("PUT", path, input("https://"+smtpmailtest.Host, password), 400, `"invalid_request"`)
	call("PUT", path, input(smtpmailtest.Host, ""), 400, `"mail_password_needed"`)
	call("PUT", path, input(smtpmailtest.Host, password), 200, `"on":true`)
	mail("normal", true)
	call("GET", path, "", 200, `"username":"boat"`)
	call("POST", path+"/test", "", 200, operatorEmail)
	if sent := <-fake.Mails; !strings.Contains(sent, "To: <"+operatorEmail+">") || !strings.Contains(sent, "boat@example.test") {
		t.Fatalf("test mail: %s", sent)
	}
	call("PUT", path, input("other.example.test", ""), 400, `"mail_password_needed"`)
	call("DELETE", path, "", 204, "")
	mail("off", false)
}
