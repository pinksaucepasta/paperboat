package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// Path-scoped `pb config force` must name the conflict it settles in the request, an unknown
// direction must be refused locally, and a path with no conflict must never reach the server.
func TestCovR2ConfigForcePathScopeAndDirection(t *testing.T) {
	root := t.TempDir()
	_ = testRuntimeRoot(t, filepath.Join(root, "state"))
	recorder := &covR2ConfigRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.addRequest()
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/config-sync/status":
			writeAPIData(t, w, api.ConfigSyncStatus{
				State: "conflict",
				Environments: []api.ConfigSyncEnvironmentState{{
					MachineID: "machine1", EnvironmentID: "machine1", Alias: "machine",
					RemoteRevision: "rev-remote-9", AssignmentVersion: 5,
					Conflicts: []api.ConfigSyncPathSummary{{Path: "cfg/editor.txt", Revision: "rev-conflict-1", Reason: "both_changed"}},
				}},
			})
		case "POST /v1/config-sync/environments/machine1/force":
			var request api.ConfigForceRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				return
			}
			recorder.addForce(request)
			writeAPIData(t, w, api.ConfigOperation{ID: "op_1", Path: request.Path, Scope: request.Scope, Action: request.Action})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)

	t.Run("unknown direction is refused before the server is called", func(t *testing.T) {
		before := recorder.totalRequests()
		_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "force", "sideways", "machine", "--yes", "--json")
		if err == nil {
			t.Fatalf("force sideways succeeded output:\n%s", combined)
		}
		if !strings.Contains(combined, "config force direction must be pull or push") {
			t.Fatalf("refusal = %q, want the direction refusal", combined)
		}
		if got := recorder.totalRequests(); got != before {
			t.Fatalf("server requests grew %d -> %d on a locally refused direction", before, got)
		}
		if forces := recorder.forceSnapshot(); len(forces) != 0 {
			t.Fatalf("force requests = %v, want none", forces)
		}
	})

	t.Run("path scope sends the conflict path and revision", func(t *testing.T) {
		stdout, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "force", "pull", "machine", "cfg/editor.txt", "--yes", "--json")
		if err != nil {
			t.Fatalf("force pull failed: %v\n%s", err, combined)
		}
		forces := recorder.forceSnapshot()
		if len(forces) != 1 {
			t.Fatalf("force requests = %d (%+v), want exactly one", len(forces), forces)
		}
		want := api.ConfigForceRequest{
			Scope: "path", Path: "cfg/editor.txt", ConflictRevision: "rev-conflict-1",
			ExpectedRemoteRevision: "rev-remote-9", ExpectedAssignmentVersion: 5,
			Action: "force_pull", Confirmation: "FORCE PULL",
		}
		if forces[0] != want {
			t.Fatalf("force request = %+v, want %+v", forces[0], want)
		}
		data := covR2ConfigData(t, stdout)
		operation, _ := data["operation"].(map[string]any)
		if data["outcome"] != "queued" || operation["id"] != "op_1" {
			t.Fatalf("reported force = %v, want outcome queued with operation op_1", data)
		}
	})

	t.Run("a path without a conflict is refused and never posted", func(t *testing.T) {
		before := len(recorder.forceSnapshot())
		_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "force", "pull", "machine", "cfg/missing.txt", "--yes", "--json")
		if err == nil {
			t.Fatalf("force on a non-conflicted path succeeded output:\n%s", combined)
		}
		if !strings.Contains(combined, "has no configuration conflict") {
			t.Fatalf("refusal = %q, want the no-conflict refusal", combined)
		}
		if got := len(recorder.forceSnapshot()); got != before {
			t.Fatalf("force requests grew %d -> %d for a path with no conflict", before, got)
		}
	})
}

// G-22 linux: right after a restart the machine has reported no remote revision yet; force must say so locally
// instead of posting an empty expected_remote_revision the server refuses as "force_confirmation_required".
func TestConfigForceBeforeTheMachineReportsARevisionIsRefusedLocally(t *testing.T) {
	root := t.TempDir()
	_ = testRuntimeRoot(t, filepath.Join(root, "state"))
	recorder := &covR2ConfigRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/config-sync/status":
			writeAPIData(t, w, api.ConfigSyncStatus{Environments: []api.ConfigSyncEnvironmentState{{
				MachineID: "machine1", EnvironmentID: "machine1", Alias: "machine", AssignmentVersion: 5,
			}}})
		case "POST /v1/config-sync/environments/machine1/force":
			recorder.addForce(api.ConfigForceRequest{})
			http.Error(w, "must not be called", http.StatusBadRequest)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)

	_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "force", "pull", "machine", "--yes", "--json")
	if err == nil || !strings.Contains(combined, "has not reported its repository's revision yet") {
		t.Fatalf("force without a remote revision: err=%v output:\n%s", err, combined)
	}
	if forces := recorder.forceSnapshot(); len(forces) != 0 {
		t.Fatalf("force requests = %v, want none", forces)
	}
}
