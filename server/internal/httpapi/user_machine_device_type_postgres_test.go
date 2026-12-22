package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
)

// PATCH /v1/machines/{id} sets, replaces and clears the device type override, still renames on an alias alone, does
// both in one request, and answers 404 for a machine the caller may not manage (the rename's own permission).
func TestUserMachinePatchDeviceTypePostgres(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated VPS PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	suffix := fmt.Sprint(time.Now().UnixNano())
	owner, other, machine := "dt_owner_"+suffix, "dt_other_"+suffix, "dt_machine_"+suffix
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, user := range []string{owner, other} {
		exec(`INSERT INTO users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@example.test','active')`, user)
	}
	exec(`INSERT INTO control_environments(id,workspace_id,owner_user_id) VALUES($1,$1,$2)`, machine, owner)
	exec(`INSERT INTO user_machines(id,user_id,environment_id,alias,platform,architecture,workspace_root,state,seat_state,device_type_detected) VALUES($1,$2,$1,'box','linux','amd64','/workspace','online','occupied','server')`, machine, owner)
	handler := userMachineRename(usermachines.New(store, audit.NewWriter(store), usermachines.Policy{}, nil), nil)
	type machineBody struct {
		Data struct {
			Alias              string  `json:"alias"`
			DeviceType         string  `json:"device_type"`
			DeviceTypeDetected string  `json:"device_type_detected"`
			DeviceTypeOverride *string `json:"device_type_override"`
		}
		Error struct{ Code string }
	}
	patch := func(user, body string) (int, machineBody) {
		t.Helper()
		recorder := patchMachine(handler, user, machine, body)
		var out machineBody
		if err := json.Unmarshal(recorder.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %d %s: %v", recorder.Code, recorder.Body.String(), err)
		}
		return recorder.Code, out
	}
	expect := func(step string, status int, got machineBody, wantStatus int, alias, effective string, override *string) {
		t.Helper()
		if status != wantStatus || got.Data.Alias != alias || got.Data.DeviceType != effective || got.Data.DeviceTypeDetected != "server" || (got.Data.DeviceTypeOverride == nil) != (override == nil) || override != nil && *got.Data.DeviceTypeOverride != *override {
			t.Fatalf("%s: status=%d %+v, want %d alias=%q effective=%q override=%v", step, status, got.Data, wantStatus, alias, effective, override)
		}
	}
	pi := "raspberry-pi"
	status, got := patch(owner, `{"device_type":"raspberry-pi"}`)
	expect("set", status, got, http.StatusOK, "box", pi, &pi)
	status, got = patch(owner, `{"alias":"renamed"}`)
	expect("alias only keeps the override", status, got, http.StatusOK, "renamed", pi, &pi)
	phone := "phone"
	status, got = patch(owner, `{"alias":"both","device_type":"phone"}`)
	expect("both", status, got, http.StatusOK, "both", phone, &phone)
	status, got = patch(owner, `{"device_type":""}`)
	expect("clear", status, got, http.StatusOK, "both", "server", nil)

	if status, got = patch(owner, `{"device_type":"quantum-toaster"}`); status != http.StatusBadRequest || got.Error.Code != "invalid_device_type" {
		t.Fatalf("invalid type: %d %q", status, got.Error.Code)
	}
	if status, got = patch(owner, `{"alias":"ignored","device_type":null}`); status != http.StatusBadRequest || got.Error.Code != "invalid_request" {
		t.Fatalf("null type: %d %q", status, got.Error.Code)
	}
	if status, got = patch(owner, `{"alias":"ignored","device_type":"quantum-toaster"}`); status != http.StatusBadRequest || got.Error.Code != "invalid_device_type" {
		t.Fatalf("invalid type with a name: %d %q", status, got.Error.Code)
	}
	var alias string
	if err := store.SQL().QueryRowContext(ctx, `SELECT alias FROM user_machines WHERE id=$1`, machine).Scan(&alias); err != nil || alias != "both" {
		t.Fatalf("a refused request renamed the machine: %q %v", alias, err)
	}
	if status, got = patch(other, `{"device_type":"phone"}`); status != http.StatusNotFound || got.Error.Code != "user_machine_not_found" {
		t.Fatalf("another user's machine: %d %q, want 404 user_machine_not_found", status, got.Error.Code)
	}
	var override *string
	if err := store.SQL().QueryRowContext(ctx, `SELECT device_type_override FROM user_machines WHERE id=$1`, machine).Scan(&override); err != nil || override != nil {
		t.Fatalf("a refused request changed the override: %v %v", override, err)
	}
}
