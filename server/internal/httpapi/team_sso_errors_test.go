package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// PLAN F19-04: a missing SSO sign-in is refused as team_sso_required on every workspace error path
// and still counts as forbidden for callers that only know ErrForbidden.
func TestTeamSSORequiredMapsEverywhere(t *testing.T) {
	if !errors.Is(workspace.ErrSSORequired, workspace.ErrForbidden) || !errors.Is(workspace.ErrSSORequired, teams.ErrSSORequired) {
		t.Fatal("SSO error must also be forbidden and teams.ErrSSORequired")
	}
	for name, write := range map[string]func(http.ResponseWriter, *http.Request, error){
		"workspace": writeWorkspaceError,
		"tunnel":    writeTunnelError,
		"favorite":  func(w http.ResponseWriter, r *http.Request, err error) { writeFavoriteWorkspaceError(w, r, err) },
	} {
		w := httptest.NewRecorder()
		write(w, httptest.NewRequest("GET", "/v1/machines", nil), workspace.ErrSSORequired)
		if w.Code != 403 || !strings.Contains(w.Body.String(), `"team_sso_required"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// These learn it from the team, whether or not the request names a workspace.
	for name, write := range map[string]func(http.ResponseWriter, *http.Request, error){"browser access": browserAccessError, "inspector": inspectorError, "team inbox": teamInboxError} {
		w := httptest.NewRecorder()
		write(w, httptest.NewRequest("POST", "/v1/browser-access/issue", nil), teams.ErrSSORequired)
		if w.Code != 403 || !strings.Contains(w.Body.String(), `"team_sso_required"`) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	// A writer that knows nothing of it passes the cause on, as an unexpected failure or as a refusal of its own.
	for _, status := range []int{403, 500, 503} {
		for name, write := range map[string]func(http.ResponseWriter, *http.Request){
			"writeError": func(w http.ResponseWriter, r *http.Request) {
				writeError(w, r, status, "x_unavailable", "Retry.", fmt.Errorf("ask: %w", workspace.ErrSSORequired))
			},
			"writeTunnelErrorFull": func(w http.ResponseWriter, r *http.Request) {
				writeTunnelErrorFull(w, r, status, "x_unavailable", "x_unavailable", "Retry.", "failed", true, "retry", nil, teams.ErrSSORequired)
			},
		} {
			w := httptest.NewRecorder()
			write(w, httptest.NewRequest("GET", "/v1/workspaces/team/recipes", nil))
			if w.Code != 403 || !strings.Contains(w.Body.String(), `"team_sso_required"`) || !strings.Contains(w.Body.String(), "needs your company sign-in") {
				t.Errorf("%s %d: %d %s", name, status, w.Code, w.Body.String())
			}
		}
	}
}
