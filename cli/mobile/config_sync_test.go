//go:build linux

package mobile

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestConfigSyncTeamRequestsAndAnswer(t *testing.T) {
	var answered string
	conflict := false
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer a" {
			t.Errorf("Authorization = %q, want Bearer a", r.Header.Get("Authorization"))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/config-sync/team-requests":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"items":[{"machine_id":"m1","machine_name":"nas","team_id":"team_1","team_name":"Acme","repository_id":"repo_1","repository_name":"dotfiles","branch":"main","changed":true}]}}`)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/machines/m1/config-assignment/team-request":
			body, _ := io.ReadAll(r.Body)
			answered = string(body)
			if conflict {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":{"code":"version_conflict","message":"The team's request changed meanwhile. Reload and look at it again."}}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	})

	out := call(t, c, "configSync.teamRequests", `{}`)
	items := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %v", out)
	}
	row := items[0].(map[string]any)
	if row["machineId"] != "m1" || row["machineName"] != "nas" || row["teamId"] != "team_1" ||
		row["teamName"] != "Acme" || row["repositoryId"] != "repo_1" ||
		row["repositoryName"] != "dotfiles" || row["branch"] != "main" || row["changed"] != true {
		t.Fatalf("row = %v", row)
	}

	if _, err := c.Call("configSync.answerTeamRequest", `{"machineId":"m1","repositoryId":"repo_1","accept":true}`); err != nil {
		t.Fatalf("answerTeamRequest: %v", err)
	}
	if !strings.Contains(answered, `"repository_id":"repo_1"`) || !strings.Contains(answered, `"accept":true`) {
		t.Fatalf("answered = %s", answered)
	}

	conflict = true
	_, err := c.Call("configSync.answerTeamRequest", `{"machineId":"m1","repositoryId":"repo_1","accept":false}`)
	if err == nil || !strings.Contains(err.Error(), `"conflict"`) || !strings.Contains(err.Error(), "changed meanwhile") {
		t.Fatalf("conflict error = %v", err)
	}

	if code := callCode(c, "configSync.answerTeamRequest", `{"machineId":"m1","repositoryId":"repo_1"}`); code != "invalid_request" {
		t.Errorf("missing accept = %q, want invalid_request", code)
	}
}

func TestConfigSyncStatusAndStop(t *testing.T) {
	state := "accepted"
	version := "3"
	stopStatus := http.StatusOK
	c, _ := apiCore(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/m1/config-assignment":
			if got := r.URL.Query().Get("workspace"); got != "personal" {
				t.Errorf("GET workspace = %q, want personal", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"id":"a1","machine_id":"m1","environment_id":"e1","consent_state":"`+state+`","version":`+version+`,"source":"team_policy","mode":"pull_only","configuration_revision":"r1","path_rules":[],"repository_bindings":[]}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/machines/m2/config-assignment":
			refuse(w, http.StatusNotFound, "not_found_or_forbidden")
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/machines/m1/config-assignment/consent":
			if r.URL.Query().Get("workspace") != "personal" || r.URL.Query().Get("expected_version") != "3" {
				t.Errorf("DELETE query = %q", r.URL.RawQuery)
			}
			if stopStatus == http.StatusNoContent {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if stopStatus == http.StatusConflict {
				refuse(w, http.StatusConflict, "version_conflict")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":{"id":"a1","machine_id":"m1","environment_id":"e1","consent_state":"revoked","version":4}}`)
		default:
			t.Errorf("unexpected %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
	})

	status := call(t, c, "configSync.status", `{"machineId":"m1"}`)
	if status["syncing"] != true || status["version"] != float64(3) {
		t.Fatalf("status = %v", status)
	}
	state, version = "revoked", "4"
	status = call(t, c, "configSync.status", `{"machineId":"m1"}`)
	if status["syncing"] != false || status["version"] != float64(4) {
		t.Fatalf("revoked status = %v", status)
	}
	if code := callCode(c, "configSync.status", `{"machineId":"m2"}`); code != "not_found" {
		t.Errorf("404 status = %q, want not_found", code)
	}

	if _, err := c.Call("configSync.stop", `{"machineId":"m1","expectedVersion":3}`); err != nil {
		t.Fatalf("stop (200): %v", err)
	}
	stopStatus = http.StatusNoContent
	if _, err := c.Call("configSync.stop", `{"machineId":"m1","expectedVersion":3}`); err != nil {
		t.Fatalf("stop (204): %v", err)
	}
	stopStatus = http.StatusConflict
	if code := callCode(c, "configSync.stop", `{"machineId":"m1","expectedVersion":3}`); code != "conflict" {
		t.Errorf("stop (409) = %q, want conflict", code)
	}
	for _, bad := range []string{`{"machineId":"m1"}`, `{"machineId":"m1","expectedVersion":-1}`, `{"machineId":"m1","expectedVersion":"3"}`} {
		if code := callCode(c, "configSync.stop", bad); code != "invalid_request" {
			t.Errorf("stop %s = %q, want invalid_request", bad, code)
		}
	}
}
