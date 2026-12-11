package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// covR2ConfigUnassignSetup starts a fake control plane where machine1 has a config assignment at
// version 4; the DELETE refuses with 409 version_conflict when refuse is set.
func covR2ConfigUnassignSetup(t *testing.T, refuse bool) (*covR2ConfigRecorder, string) {
	t.Helper()
	root := t.TempDir()
	_ = testRuntimeRoot(t, filepath.Join(root, "state"))
	recorder := &covR2ConfigRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.addRequest()
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/machines":
			writeAPIData(t, w, api.UserMachinePage{
				Items:      []api.UserMachine{{ID: "machine1", Alias: "machine"}},
				Pagination: api.Pagination{Limit: 200, Total: 1},
			})
		case "GET /v1/machines/machine1/config-assignment":
			writeAPIData(t, w, map[string]any{"version": 4})
		case "DELETE /v1/machines/machine1/config-assignment":
			recorder.addCall("server:delete")
			recorder.setDeleteExpectedVersion(r.URL.Query().Get("expected_version"))
			if refuse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "version_conflict", "message": "assignment changed under you"}})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, server.URL)

	previous := configServiceManager
	configServiceManager = func(_ context.Context, machineID string, install bool) error {
		recorder.addCall(fmt.Sprintf("service:%v:%s", install, machineID))
		return nil
	}
	t.Cleanup(func() { configServiceManager = previous })
	return recorder, configPath
}

// Unassign stops the local config worker before asking the server, and when the server refuses it
// reinstalls the worker so a failed unassign leaves the machine as it was.
func TestCovR2ConfigUnassignRestoresServiceWhenServerRefuses(t *testing.T) {
	t.Run("server refusal reinstalls the service and surfaces the conflict", func(t *testing.T) {
		recorder, configPath := covR2ConfigUnassignSetup(t, true)

		_, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "unassign", "machine", "--yes", "--json")
		if err == nil {
			t.Fatalf("unassign succeeded against a refusing server output:\n%s", combined)
		}
		wantCalls := []string{"service:false:machine1", "server:delete", "service:true:machine1"}
		if calls := recorder.callsSnapshot(); !slices.Equal(calls, wantCalls) {
			t.Fatalf("call order = %v, want %v", calls, wantCalls)
		}
		if got := recorder.deleteExpectedVersionSnapshot(); got != "4" {
			t.Fatalf("delete expected_version = %q, want the fetched assignment version 4", got)
		}
		if !strings.Contains(combined, "version_conflict") {
			t.Fatalf("refusal output = %q, want the server's version_conflict surfaced", combined)
		}
	})

	t.Run("confirmed unassign stops the service once and never reinstalls it", func(t *testing.T) {
		recorder, configPath := covR2ConfigUnassignSetup(t, false)

		stdout, combined, err := covR2ConfigExecute(t, "--config", configPath, "config", "unassign", "machine", "--yes", "--json")
		if err != nil {
			t.Fatalf("unassign failed: %v\n%s", err, combined)
		}
		wantCalls := []string{"service:false:machine1", "server:delete"}
		if calls := recorder.callsSnapshot(); !slices.Equal(calls, wantCalls) {
			t.Fatalf("call order = %v, want %v", calls, wantCalls)
		}
		if got := recorder.deleteExpectedVersionSnapshot(); got != "4" {
			t.Fatalf("delete expected_version = %q, want the fetched assignment version 4", got)
		}
		data := covR2ConfigData(t, stdout)
		environment, _ := data["environment"].(map[string]any)
		if data["state"] != "unassigned" || data["outcome"] != "confirmed" || environment["id"] != "machine1" {
			t.Fatalf("reported unassignment = %v, want state unassigned, outcome confirmed, environment machine1", data)
		}
	})
}
