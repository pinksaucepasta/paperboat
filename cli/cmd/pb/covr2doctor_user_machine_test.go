package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// doctorUserMachine must return the machine whose ID matches (not the first
// listed), refuse a resolved ID absent from the account, and propagate a
// list failure typed instead of converting it to the missing-machine error.
func TestCovR2DoctorUserMachineFoundMissingAndError(t *testing.T) {
	machines := []api.UserMachine{
		{ID: "machine-other", EnvironmentID: "env-other", Alias: "other-alias", InstallationGeneration: 3},
		{ID: "machine-wanted", EnvironmentID: "env-wanted", Alias: "wanted-alias", InstallationGeneration: 7},
	}
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/machines" {
			http.NotFound(w, r)
			return
		}
		writeAPIData(t, w, map[string]any{
			"items":      machines,
			"pagination": map[string]any{"limit": 200, "offset": 0, "total": len(machines), "next_offset": nil},
		})
	}))
	defer backend.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := api.New(backend.URL, config.Credential{AccessToken: "fixture-token"}, backend.Client())

	found, err := doctorUserMachine(ctx, client, "machine-wanted")
	if err != nil {
		t.Fatalf("found machine: %v", err)
	}
	if found.ID != "machine-wanted" || found.EnvironmentID != "env-wanted" || found.Alias != "wanted-alias" || found.InstallationGeneration != 7 {
		t.Fatalf("returned %+v, want the second listed machine (machine-wanted)", found)
	}

	missing, err := doctorUserMachine(ctx, client, "machine-absent")
	if err == nil || !strings.Contains(err.Error(), "missing from the account") {
		t.Fatalf("absent machine error = %v, want missing-from-account refusal", err)
	}
	if missing.ID != "" || missing.Alias != "" || missing.EnvironmentID != "" {
		t.Fatalf("absent machine returned %+v, want zero machine", missing)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("list calls = %d, want 2 (one page per lookup)", got)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "internal_error", "message": "fixture failure"}})
	}))
	defer failing.Close()
	errClient := api.New(failing.URL, config.Credential{AccessToken: "fixture-token"}, failing.Client())

	machine, err := doctorUserMachine(ctx, errClient, "machine-wanted")
	var refusal *api.APIError
	if !errors.As(err, &refusal) || refusal.Status != http.StatusInternalServerError || refusal.Code != "internal_error" {
		t.Fatalf("list failure error = %v, want propagated 500 internal_error APIError", err)
	}
	if strings.Contains(err.Error(), "missing from the account") {
		t.Fatalf("list failure converted to missing-machine error: %v", err)
	}
	if machine.ID != "" || machine.Alias != "" || machine.EnvironmentID != "" {
		t.Fatalf("list failure returned %+v, want zero machine", machine)
	}
}
