package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// A member whose team asks for its own sign-in hears that, not that recordings are unavailable.
func TestSharedRecordingAsksForTheTeamsSignIn(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeRecordingShareResult(recorder, httptest.NewRequest(http.MethodPost, "/v1/recording-shares/x/open", nil), nil, teams.ErrSSORequired)
	if recorder.Code != http.StatusForbidden || !strings.Contains(recorder.Body.String(), "team_sso_required") {
		t.Fatalf("answer = %d %s", recorder.Code, recorder.Body)
	}
}
