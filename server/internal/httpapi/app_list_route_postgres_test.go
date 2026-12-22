package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// GET /v1/apps answers the console's cookie session and a CLI bearer with machines:read, refuses a bearer without
// that scope and a workspace the caller is not in, and takes no anonymous request.
func TestAppListRouteAuthPostgres(t *testing.T) {
	f := newSendPrepareFixture(t)
	get := func(path string, cookies []*http.Cookie, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		addCookies(req, cookies)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		f.router.ServeHTTP(rec, req)
		return rec
	}
	page := func(rec *httptest.ResponseRecorder) (ids []string, total int) {
		t.Helper()
		var body struct {
			Data struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"items"`
				Total int `json:"total"`
			} `json:"data"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("body %q: %v", rec.Body.String(), err)
		}
		for _, item := range body.Data.Items {
			ids = append(ids, item.ID)
		}
		return ids, body.Data.Total
	}
	email := "apps-user-" + f.suffix + "@invalid.test"
	cookies := loginCookies(t, f.router, "apps_user_"+f.suffix+":"+email+":Apps")
	account := userIDByEmail(t, f.store, email)
	app := "machine_route_" + f.suffix
	f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,last_used_at)
VALUES($1,$2,'paperboat','Pixel','app','android','{machines:connect}','active',now(),now(),now())`, "session_"+app, account)
	f.exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'Pixel','android',now())`, app, account, "session_"+app)

	if rec := get("/v1/apps", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d, want 401", rec.Code)
	}
	if rec := get("/v1/apps", cookies, ""); rec.Code != http.StatusOK {
		t.Fatalf("cookie session = %d %s, want 200", rec.Code, rec.Body.String())
	} else if ids, total := page(rec); len(ids) != 1 || ids[0] != app || total != 1 {
		t.Fatalf("cookie session listed %v total %d, want the account's app", ids, total)
	}

	// A workspace the caller is no member of is refused, whoever asks.
	ownerEmail := "apps-owner-" + f.suffix + "@invalid.test"
	loginCookies(t, f.router, "apps_owner_"+f.suffix+":"+ownerEmail+":Owner")
	teamID := "apps-team-" + f.suffix
	if _, err := f.authority.Create(f.ctx, userIDByEmail(t, f.store, ownerEmail), teams.CreateRequest{OperationID: "create", TeamID: teamID}); err != nil {
		t.Fatal(err)
	}
	if rec := get("/v1/apps?workspace="+teamID, cookies, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("a team the user is not in = %d %s, want 403", rec.Code, rec.Body.String())
	}

	tokens := authorizeCLI(t, f.router, cookies)
	if rec := get("/v1/apps", nil, tokens.AccessToken); rec.Code != http.StatusOK {
		t.Fatalf("CLI bearer with machines:read = %d %s, want 200", rec.Code, rec.Body.String())
	}
	f.exec(`UPDATE paperboat.cli_client_sessions SET scopes=ARRAY['machines:connect']::text[] WHERE id=$1`, tokens.CLIClientSessionID)
	if rec := get("/v1/apps", nil, tokens.AccessToken); rec.Code != http.StatusForbidden {
		t.Fatalf("CLI bearer without machines:read = %d %s, want 403", rec.Code, rec.Body.String())
	}
}
