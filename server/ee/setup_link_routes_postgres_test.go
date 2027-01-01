package ee

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

// The cookie of a setup link opens the link's routes and nothing else, and those do nothing without it.
func setupLinkOpensItsOwnRoutesOnly(t *testing.T, w *ssoWalk) {
	const token = "sso-walk-setup-link-token-0123456789abcdef"
	w.exec(`INSERT INTO paperboat.team_setup_links(id,team_id,created_by,token_hash,expires_at) VALUES('setup_walk',$1,$2,sha256(convert_to($3,'UTF8')),now()+interval '1 day')`, ssoTeam, ssoBoss, token)
	t.Cleanup(func() { cleanSetupLink(t, w.server.Store()) })
	var cookie *http.Cookie
	send := func(method, path, body, origin string, with bool) (int, string, *httptest.ResponseRecorder) {
		t.Helper()
		w.counter++
		request := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
		request.RemoteAddr = "10.9.0." + string(rune('1'+w.counter%9)) + ":4000"
		request.Header.Set("Content-Type", "application/json")
		if origin != "" {
			request.Header.Set("Origin", origin)
		}
		if with {
			request.AddCookie(cookie)
		}
		recorder := httptest.NewRecorder()
		w.server.Handler().ServeHTTP(recorder, request)
		var out struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &out)
		return recorder.Code, out.Error.Code, recorder
	}
	if status, code, _ := send("POST", "/v1/setup-link", `{"token":"`+token+`"}`, "https://evil.example.test", false); status != 403 || code != "origin_failed" {
		t.Fatalf("opened from another site: %d %s", status, code)
	}
	if status, code, _ := send("POST", "/v1/setup-link", `{"token":"guess"}`, rolesOrigin, false); status != 410 || code != "setup_link_ended" {
		t.Fatalf("a guess: %d %s", status, code)
	}
	status, _, answer := send("POST", "/v1/setup-link", `{"token":"`+token+`"}`, rolesOrigin, false)
	if status != http.StatusOK || len(answer.Result().Cookies()) != 1 || strings.Contains(answer.Body.String(), token) {
		t.Fatalf("open the link: %d %s", status, answer.Body)
	}
	if cookie = answer.Result().Cookies()[0]; !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || cookie.Value == token || cookie.Name != auth.SetupCookieName && cookie.Name != auth.DevSetupCookieName {
		t.Fatalf("the cookie: %+v", cookie)
	}
	for _, r := range ssoRoutes(t) {
		if !strings.HasPrefix(r.path, "/v1/setup-link/") && r.name != "GET /v1/setup-link" {
			continue
		}
		path := strings.Replace(r.path, "{domain}", "example.test", 1)
		if status, code, _ := send(r.method, path, "{}", rolesOrigin, false); status != 410 || code != "setup_link_ended" {
			t.Errorf("%s without the link: %d %s", r.name, status, code)
		}
		if r.method != "GET" {
			if status, code, _ := send(r.method, path, "{}", "", true); status != 403 || code != "origin_failed" {
				t.Errorf("%s from nowhere: %d %s", r.name, status, code)
			}
		}
	}
	for _, page := range []string{"", "?team=another-team"} {
		if status, code, _ := send("PUT", "/v1/setup-link/identity/oidc"+page, "{}", rolesOrigin, true); status != 409 || code != "setup_link_other_team" {
			t.Errorf("a page of another link (%q): %d %s", page, status, code)
		}
	}
	if status, _, answer := send("GET", "/v1/setup-link/identity?team="+ssoTeam, "", "", true); status != http.StatusOK || strings.Contains(answer.Body.String(), ssoAdmin) {
		t.Errorf("the settings: %d %s", status, answer.Body)
	}
	for _, refused := range []string{"DELETE /v1/setup-link/identity/oidc", "DELETE /v1/setup-link/identity/scim", "DELETE /v1/setup-link/identity/domains/example.test", "PUT /v1/setup-link/identity/sso",
		"PUT /v1/setup-link/identity/exempt", "PUT /v1/setup-link/identity/directory", "GET /v1/setup-link/identity/log", "POST /v1/setup-link/identity/setup-link", "GET /v1/teams/" + ssoTeam, "GET /v1/teams/" + ssoTeam + "/identity", "GET /v1/me", "GET /v1/machines", "PUT /v1/teams/" + ssoTeam + "/identity/sso"} {
		method, path, _ := strings.Cut(refused, " ")
		if status, _, _ := send(method, path, "{}", rolesOrigin, true); status != 401 && status != 404 && status != 405 {
			t.Errorf("%s with the link's cookie: %d", refused, status)
		}
	}
}

func cleanSetupLink(t *testing.T, store *db.DB) {
	t.Helper()
	if _, err := store.SQL().Exec(`DELETE FROM paperboat.team_setup_links WHERE team_id=$1`, ssoTeam); err != nil {
		t.Error(err)
	}
}
