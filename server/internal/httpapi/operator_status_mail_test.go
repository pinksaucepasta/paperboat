package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
)

// A launch check reads mail_mode to find a server that sends no mail: record-only, or without a mail server.
func TestOperatorStatusReportsMailMode(t *testing.T) {
	for want, mail := range map[string]config.TransactionalMail{"off": {}, "normal": {SMTPHost: "smtp.example.test"}, "record_only": {SMTPHost: "smtp.example.test", RecordOnly: true}} {
		cfg := config.Default()
		cfg.Mail = mail
		rec := httptest.NewRecorder()
		operatorStatus(Options{Config: cfg}).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/admin/status", nil))
		var body struct {
			Data struct {
				Configuration map[string]any `json:"configuration"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK || body.Data.Configuration["mail_mode"] != want {
			t.Fatalf("want %s: code=%d err=%v mail_mode=%v", want, rec.Code, err, body.Data.Configuration["mail_mode"])
		}
	}
}
