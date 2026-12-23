package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
)

// A held poll of a pending sign-in answers when the browser decides, not at the next poll, and is one poll for the
// poll interval: the approval inside that interval is not refused with slow_down.
func TestHeldDevicePollAnswersTheDecisionAtOnce(t *testing.T) {
	_, router := newAuthIntegrationRouter(t)
	cookies := loginCookies(t, router, "workos_held:held@example.com:Held User")
	poll := func(code string, wait int) (int, string, time.Duration) {
		body, _ := json.Marshal(map[string]any{"client_id": "paperboat", "device_code": code, "wait_seconds": wait})
		req := httptest.NewRequest(http.MethodPost, "/v1/auth/device/token", bytes.NewReader(body))
		req.RemoteAddr = "198.51.100.31:1234"
		rec := httptest.NewRecorder()
		started := time.Now()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), time.Since(started)
	}
	for decision, want := range map[string]struct {
		status int
		text   string
	}{"approve": {http.StatusOK, `"access_token"`}, "deny": {http.StatusBadRequest, `access_denied`}} {
		grant := authorizeDevice(t, router)
		decided := make(chan int, 1)
		go func() {
			time.Sleep(700 * time.Millisecond)
			req := httptest.NewRequest(http.MethodPost, "/v1/auth/device/requests/"+grant.UserCode+"/"+decision, nil)
			addCookies(req, cookies)
			req.Header.Set(auth.CSRFHeaderName, csrfCookie(t, cookies))
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)
			decided <- rec.Code
		}()
		status, body, took := poll(grant.DeviceCode, 10)
		if code := <-decided; code >= 300 {
			t.Fatalf("%s status=%d", decision, code)
		}
		if status != want.status || !bytes.Contains([]byte(body), []byte(want.text)) {
			t.Fatalf("%s: poll status=%d, want %d with %s", decision, status, want.status, want.text)
		}
		if took < 700*time.Millisecond || took > 5*time.Second {
			t.Fatalf("%s answered after %s", decision, took)
		}
	}
	grant := authorizeDevice(t, router)
	if status, body, took := poll(grant.DeviceCode, 1); status != http.StatusBadRequest || !bytes.Contains([]byte(body), []byte("authorization_pending")) || took < time.Second {
		t.Fatalf("undecided: status=%d after %s, want authorization_pending after the wait", status, took)
	}
	if status, _, took := poll("unknown-device-code", 10); status != http.StatusBadRequest || took > 5*time.Second {
		t.Fatalf("unknown code: status=%d after %s, want a refusal without a wait", status, took)
	}
}
