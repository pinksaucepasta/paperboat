package routes

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/ee/billing"
	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
	"github.com/pinksaucepasta/paperboat/server/internal/legalconsent"
)

func TestTeamHTTPPrincipalAndStrictBody(t *testing.T) {
	service := billing.NewWorkspaceService(nil, nil, "")
	handler := paidTeamCreation(service, []string{"https://console.example.test"})
	valid := `{"operation_id":"op_a","team_id":"team-a","seats":1,"interval":"month","success_url":"https://console.example.test/success","cancel_url":"https://console.example.test/cancel","terms_version":"` + legalconsent.Version + `"}`
	for _, tc := range []struct {
		name, body, key string
		authenticated   bool
		status          int
	}{
		{"anonymous", valid, "op_a", false, 401},
		{"actor substitution", strings.TrimSuffix(valid, "}") + `,"account_id":"victim"}`, "op_a", true, 400},
		{"bounded body", `{"operation_id":"op_a","team_id":"` + strings.Repeat("a", 17<<10) + `"}`, "op_a", true, 400},
		{"free creation rejected", `{"operation_id":"op_a","team_id":"team-a"}`, "op_a", true, 400},
		{"missing idempotency header", valid, "", true, 400},
		{"different idempotency header", valid, "op_b", true, 400},
		{"external return origin", strings.ReplaceAll(valid, "console.example.test", "attacker.example.test"), "op_a", true, 400},
		{"no consent", strings.Replace(valid, legalconsent.Version, "", 1), "op_a", true, 400},
		{"old consent version", strings.Replace(valid, legalconsent.Version, "2020-01-01", 1), "op_a", true, 400},
		{"valid purchase reaches billing provider guard", valid, "op_a", true, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/v1/teams", strings.NewReader(tc.body))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", tc.key)
			if tc.authenticated {
				r = r.WithContext(httpapi.WithUser(r.Context(), auth.User{ID: "current_actor"}, nil))
			}
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.status {
				t.Fatalf("status=%d want=%d", w.Code, tc.status)
			}
		})
	}
}
