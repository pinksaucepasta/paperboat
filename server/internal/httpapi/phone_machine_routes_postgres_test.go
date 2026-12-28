package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/auth"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
)

// The machine routes take a phone's id: it is read, renamed and removed there, and a route for something a phone does
// not have says so by name instead of "not found". Another account's phone stays unknown.
func TestMachineRoutesKnowAPhonePostgres(t *testing.T) {
	f := newSendPrepareFixture(t, func(o *Options) { o.Policy = o.Teams.(*teams.Service) })
	account := func(name string) (cookies []*http.Cookie, id string) {
		email := name + "-" + f.suffix + "@invalid.test"
		cookies = loginCookies(t, f.router, name+"_"+f.suffix+":"+email+":"+name)
		return cookies, userIDByEmail(t, f.store, email)
	}
	mine, me := account("phone-owner")
	theirs, them := account("phone-other")
	const phone, foreign = "machine_route_mine", "machine_route_theirs"
	for id, user := range map[string]string{phone: me, foreign: them} {
		f.exec(`INSERT INTO paperboat.cli_client_sessions(id,user_id,client_id,client_label,device_type,os,scopes,state,created_at,approved_at,last_used_at)
VALUES($1,$2,'paperboat','Pocket','app','android','{machines:connect}','active',now(),now(),now())`, "session_"+id, user)
		f.exec(`INSERT INTO paperboat.phones(id,user_id,installation_hash,session_id,name,os,created_at) VALUES($1,$2,$3,$3,'Pocket','android',now())`, id, user, "session_"+id)
	}
	desktop := authorizeCLI(t, f.router, mine)
	do := func(method, path, body string, cookies []*http.Cookie, bearer string) (int, string) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		} else {
			addCookies(r, cookies)
			r.Header.Set(auth.CSRFHeaderName, csrfCookie(t, cookies))
		}
		r.Header.Set("Idempotency-Key", strings.ReplaceAll(path, "/", "-"))
		w := httptest.NewRecorder()
		f.router.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := do("GET", "/v1/machines", "", mine, ""); code != 200 || !strings.Contains(body, `"id":"`+phone+`"`) || strings.Contains(body, foreign) {
		t.Fatalf("list = %d %s", code, body)
	}
	if code, body := do("GET", "/v1/machines?platform=app", "", mine, ""); code != 200 || !strings.Contains(body, `"id":"`+phone+`"`) || strings.Contains(body, foreign) {
		t.Fatalf("app filter = %d %s", code, body)
	}
	if code, body := do("GET", "/v1/machines/"+phone, "", mine, ""); code != 200 || !strings.Contains(body, `"alias":"Pocket"`) || !strings.Contains(body, `"app":{`) || strings.Contains(body, "session_"+phone) {
		t.Fatalf("read = %d %s", code, body)
	}
	// Both change the machine list, so an open console's wait must hear them.
	inventory := func() (generation int64) {
		t.Helper()
		if err := f.store.SQL().QueryRowContext(f.ctx, `SELECT coalesce(sum(generation),0) FROM paperboat.account_topic_generations WHERE account_id=$1 AND topic='inventory'`, me).Scan(&generation); err != nil {
			t.Fatal(err)
		}
		return generation
	}
	before := inventory()
	if code, body := do("PATCH", "/v1/machines/"+phone, `{"alias":"My Pixel"}`, nil, desktop.AccessToken); code != 200 || !strings.Contains(body, `"alias":"My Pixel"`) {
		t.Fatalf("rename = %d %s", code, body)
	}
	if inventory() <= before {
		t.Error("renaming a phone did not move the account's inventory")
	}
	// A phone's icon is chosen like a computer's: the same request and values, and "" returns to a phone.
	before = inventory()
	if code, body := do("PATCH", "/v1/machines/"+phone, `{"device_type":"laptop"}`, mine, ""); code != 200 || !strings.Contains(body, `"device_type":"laptop","device_type_detected":"phone","device_type_override":"laptop"`) {
		t.Fatalf("device type = %d %s", code, body)
	}
	if inventory() <= before {
		t.Error("changing a phone's icon did not move the account's inventory")
	}
	if code, body := do("GET", "/v1/machines", "", mine, ""); code != 200 || !strings.Contains(body, `"device_type_override":"laptop"`) {
		t.Errorf("machine list after a chosen icon = %d %s", code, body)
	}
	if code, body := do("PATCH", "/v1/machines/"+phone, `{"device_type":""}`, mine, ""); code != 200 || !strings.Contains(body, `"device_type":"phone","device_type_detected":"phone","device_type_override":null`) || !strings.Contains(body, `"alias":"My Pixel"`) {
		t.Fatalf("back to Automatic = %d %s", code, body)
	}
	if code, body := do("PATCH", "/v1/machines/"+phone, `{"device_type":"toaster"}`, mine, ""); code != 400 || !strings.Contains(body, `"invalid_device_type"`) {
		t.Fatalf("unlisted type = %d %s", code, body)
	}
	if code, _ := do("PATCH", "/v1/machines/"+foreign, `{"device_type":"laptop"}`, mine, ""); code != 404 {
		t.Errorf("another account's phone icon = %d, want 404", code)
	}
	for _, route := range []struct{ method, path, body, says string }{
		{"GET", "/terminal-sessions", "", "it has no terminal"},
		{"POST", "/terminal-sessions", `{"name":"x","idempotency_key":"k"}`, "it has no terminal"},
		{"POST", "/connection-descriptor", `{"source_machine_id":"machine_none"}`, "it has no terminal"},
		{"GET", "/connection-readiness", "", "it has no terminal"},
		{"POST", "/exec-descriptor", `{"source_machine_id":"machine_none","operation_id":"00000000-0000-4000-8000-000000000001"}`, "it runs no commands"},
		{"POST", "/ssh-descriptor", `{"source_machine_id":"machine_none","operation_id":"00000000-0000-4000-8000-000000000001"}`, "it has no SSH"},
		{"POST", "/file-transfer-descriptor", `{"source_machine_id":"machine_none","transfer_mode":"automatic","declared_bytes":1}`, "send files to it with"},
		{"GET", "/update-status", "", "it updates the app itself"},
		{"GET", "/maintenance-approvals", "", "it updates the app itself"},
		{"POST", "/disconnect", "", "it can only receive files"},
	} {
		code, body := do(route.method, "/v1/machines/"+phone+route.path, route.body, nil, desktop.AccessToken)
		if code != 409 || !strings.Contains(body, `"machine_is_an_app"`) || !strings.Contains(body, "My Pixel runs the Paperboat app: "+route.says) {
			t.Errorf("%s %s = %d %s, want the phone named and %q", route.method, route.path, code, body, route.says)
		}
		if code, body := do(route.method, "/v1/machines/"+foreign+route.path, route.body, nil, desktop.AccessToken); code < 400 || strings.Contains(body, "Pocket") || strings.Contains(body, "a phone") {
			t.Errorf("%s %s of another account's phone = %d %s", route.method, route.path, code, body)
		}
	}
	for _, method := range []string{"GET", "DELETE"} {
		if code, _ := do(method, "/v1/machines/"+foreign, "", mine, ""); code != 404 {
			t.Errorf("%s another account's phone = %d, want 404", method, code)
		}
	}
	// An app is tagged like a machine, and a rule on its tag gives it nothing.
	before = inventory()
	if code, body := do("PUT", "/v1/workspaces/personal/machines/"+phone+"/tags", `{"tags":["tag:pocket"],"expected_version":0}`, mine, ""); code != 200 || !strings.Contains(body, `"tags":["tag:pocket"]`) {
		t.Fatalf("tag = %d %s", code, body)
	}
	if inventory() <= before {
		t.Error("tagging an app did not move the account's inventory")
	}
	if code, body := do("PUT", "/v1/workspaces/personal/machines/"+foreign+"/tags", `{"tags":["tag:pocket"],"expected_version":0}`, mine, ""); code != 404 {
		t.Errorf("tag another account's app = %d %s", code, body)
	}
	for path, want := range map[string]bool{"/v1/machines/" + phone: true, "/v1/machines?tag=pocket": true, "/v1/workspaces/personal/tags": true, "/v1/machines?tag=none": false} {
		code, body := do("GET", path, "", mine, "")
		if code != 200 || strings.Contains(body, phone) != want || want && !strings.Contains(body, "tag:pocket") {
			t.Errorf("GET %s = %d %s", path, code, body)
		}
	}
	if code, body := do("PUT", "/v1/workspaces/personal/policy", `{"policy":"{\"tags\":{\"tag:pocket\":[\"machine:My Pixel\"]},\"rules\":[{\"src\":[\"*\"],\"dst\":[\"tag:pocket\"],\"allow\":[\"*\"]}]}","expected_version":0}`, mine, ""); code != 200 {
		t.Fatalf("rule on the tag = %d %s", code, body)
	}
	if code, body := do("GET", "/v1/machines/"+phone, "", mine, ""); code != 200 || !strings.Contains(body, `"tags":["tag:pocket"]`) || !strings.Contains(body, `"permissions":["files"]`) {
		t.Errorf("app under a rule on its tag = %d %s", code, body)
	}
	if code, body := do("GET", "/v1/machines/"+phone+"/terminal-sessions", "", nil, desktop.AccessToken); code != 409 || !strings.Contains(body, `"machine_is_an_app"`) {
		t.Errorf("terminal under a rule on its tag = %d %s", code, body)
	}
	// Removing a phone signs it out, which needs the scope that signs out other clients.
	f.exec(`UPDATE paperboat.cli_client_sessions SET scopes=ARRAY['machines:read','machines:connect']::text[] WHERE id=$1`, desktop.CLIClientSessionID)
	if code, _ := do("DELETE", "/v1/machines/"+phone, "", nil, desktop.AccessToken); code == 200 {
		t.Error("a client without clients:revoke removed the phone")
	}
	before = inventory()
	if code, body := do("DELETE", "/v1/machines/"+phone, "", mine, ""); code != 200 {
		t.Fatalf("remove = %d %s", code, body)
	}
	if inventory() <= before {
		t.Error("removing a phone did not move the account's inventory")
	}
	if code, _ := do("GET", "/v1/machines/"+phone, "", mine, ""); code != 404 {
		t.Errorf("a removed phone answers %d", code)
	}
	if code, _ := do("GET", "/v1/machines/"+foreign, "", theirs, ""); code != 200 {
		t.Errorf("the other account's phone answers %d", code)
	}
}
