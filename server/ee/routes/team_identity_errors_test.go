package routes

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pinksaucepasta/paperboat/server/ee/teamidentity"
	"github.com/pinksaucepasta/paperboat/server/internal/httpapi"
)

// P-27: a provider refusal (WorkOS 400) is a 422 that says what was rejected and does not ask for a retry; a provider
// outage stays the retryable 503.
func TestTeamIdentityProviderRefusalIsNotUnavailability(t *testing.T) {
	answer := func(err error) (int, httpapi.ErrorResponse) {
		recorder := httptest.NewRecorder()
		writeTeamIdentityError(recorder, httptest.NewRequest(http.MethodPost, "/v1/teams/team_1/identity/portal", nil), err)
		var body httpapi.ErrorResponse
		if decodeErr := json.Unmarshal(recorder.Body.Bytes(), &body); decodeErr != nil {
			t.Fatalf("body %q: %v", recorder.Body.String(), decodeErr)
		}
		return recorder.Code, body
	}
	refusal := fmt.Errorf("portal: %w", teamidentity.ErrWorkOS{Step: "create organization", Status: http.StatusBadRequest, Code: "domain_taken", Reason: "Domain example.test is already in use."})
	status, body := answer(refusal)
	if status != http.StatusUnprocessableEntity || body.Error.Code != "sso_provider_rejected" ||
		!strings.Contains(body.Error.Message, "refused this request: Domain example.test is already in use.") ||
		strings.Contains(strings.ToLower(body.Error.Message), "try again") || body.Error.Details["provider_code"] != "domain_taken" {
		t.Fatalf("refusal: %d %+v", status, body.Error)
	}
	status, body = answer(teamidentity.ErrWorkOS{Step: "create organization", Status: http.StatusBadRequest})
	if status != http.StatusUnprocessableEntity || body.Error.Message != "The SSO provider refused this request. Check the team's SSO settings and domain; retrying unchanged will not help." {
		t.Fatalf("refusal without reason: %d %+v", status, body.Error)
	}
	for _, outage := range []error{teamidentity.ErrWorkOS{Step: "create organization", Status: http.StatusBadGateway}, teamidentity.ErrWorkOS{Step: "x", Status: http.StatusUnauthorized}, teamidentity.ErrWorkOS{Step: "create organization", Cause: errors.New("dial tcp: timeout")}} {
		if status, body := answer(outage); status != http.StatusServiceUnavailable || body.Error.Code != "sso_provider_unavailable" {
			t.Fatalf("%v: %d %+v", outage, status, body.Error)
		}
	}
	// Our own failure is never blamed on the provider: a database error is a 500, a saturated one database_busy.
	if status, body := answer(fmt.Errorf("portal: %w", errors.New("read team: connection reset"))); status != http.StatusInternalServerError || body.Error.Code != "internal_error" {
		t.Fatalf("database error: %d %+v", status, body.Error)
	}
	busy := fmt.Errorf("portal: %w", &pgconn.PgError{Code: "55P03"})
	if status, body := answer(busy); status != http.StatusServiceUnavailable || body.Error.Code != "database_busy" {
		t.Fatalf("lock timeout: %d %+v", status, body.Error)
	}
}
