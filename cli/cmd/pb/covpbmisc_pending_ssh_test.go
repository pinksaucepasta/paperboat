package main

import (
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

func TestCovPbMiscPendingSSHDescriptor(t *testing.T) {
	// Distinct sentinels: every field is a string, so a swap compiles and only these catch it.
	machine := api.UserMachine{
		ID:            "cov-machine-id",
		EnvironmentID: "cov-environment-id",
		Alias:         "cov-machine-alias",
		WorkspaceRoot: "/cov-workspace-root",
	}

	before := time.Now()
	got := pendingSSHDescriptor(machine, "cov-operation-id")
	after := time.Now()

	if got.OperationID != "cov-operation-id" {
		t.Errorf("OperationID = %q, want %q", got.OperationID, "cov-operation-id")
	}
	// Environment.ID is the environment id, ResourceID the machine id, Root the workspace root;
	// Alias and State stay empty.
	wantEnvironment := api.Environment{
		ID:         "cov-environment-id",
		Kind:       "machine",
		ResourceID: "cov-machine-id",
		Root:       "/cov-workspace-root",
	}
	if got.Environment != wantEnvironment {
		t.Errorf("Environment = %+v, want %+v", got.Environment, wantEnvironment)
	}

	// Both expiries are now+2min: each was taken between before and after.
	low := before.Add(2 * time.Minute)
	high := after.Add(2 * time.Minute)
	for name, expiry := range map[string]time.Time{
		"ExpiresAt":      got.ExpiresAt,
		"Auth.ExpiresAt": got.Auth.ExpiresAt,
	} {
		if expiry.Before(low) || expiry.After(high) {
			t.Errorf("%s = %v, want within [%v, %v] (now+2min)", name, expiry, low, high)
		}
	}
}
