package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

func TestIssueNativePrivateGrantValidatesBoundTarget(t *testing.T) {
	expiresAt := time.Now().UTC().Add(time.Minute)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/native-private-access/grants" || r.Header.Get("Authorization") != "Bearer machine-token" {
			t.Fatalf("request=%s %s authorization=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		var request NativePrivateGrantRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.OperationID != "operation_native_1" || request.ResourceID != "machine_1" || request.RouteID != "tcp:5432" || request.Protocol != "tcp" {
			t.Fatalf("request=%+v err=%v", request, err)
		}
		writeData(w, http.StatusOK, map[string]any{
			"target":     map[string]any{"account_id": "usr_1", "user_id": "usr_1", "environment_id": "env_1", "machine_id": "machine_1", "access_session_id": "umas_1", "resource_kind": "machine_service", "resource_id": "machine_1", "resource_generation": 2, "route_id": "tcp:5432", "route_generation": 3, "target_generation": 4, "protocol": "tcp", "target_scheme": "tcp", "target_address": "127.0.0.1:5432", "cli_client_session_id": "session_cli", "installation_generation": 1, "boot_id": "boot_1", "policy_generation": 1, "announcement_generation": 1},
			"credential": "signed-native-private-credential", "expires_at": expiresAt,
		})
	}))
	defer server.Close()
	grant, err := New(server.URL, config.Credential{AccessToken: "machine-token"}, nil).IssueNativePrivateGrant(context.Background(), NativePrivateGrantRequest{OperationID: "operation_native_1", ResourceKind: "machine_service", ResourceID: "machine_1", RouteID: "tcp:5432", Protocol: "tcp"})
	if err != nil {
		t.Fatal(err)
	}
	binding, err := grant.Binding()
	if err != nil || len(binding) == 0 {
		t.Fatalf("binding=%q err=%v", binding, err)
	}
}

func TestIssueNativePrivateGrantRejectsUnsafeServerTarget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeData(w, http.StatusOK, map[string]any{
			"target":     map[string]any{"account_id": "usr_1", "user_id": "usr_1", "environment_id": "env_1", "machine_id": "machine_1", "access_session_id": "umas_1", "resource_kind": "machine_service", "resource_id": "machine_1", "resource_generation": 1, "route_id": "tcp:3000", "route_generation": 1, "target_generation": 1, "protocol": "tcp", "target_scheme": "tcp", "target_address": "192.0.2.1:3000"},
			"credential": "credential", "expires_at": time.Now().UTC().Add(time.Minute),
		})
	}))
	defer server.Close()
	if _, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).IssueNativePrivateGrant(context.Background(), NativePrivateGrantRequest{}); err == nil {
		t.Fatal("unsafe non-loopback target accepted")
	}
}

// A LAN grant keeps its actor fences in the rebuilt binding and is refused when it targets the metadata service.
func TestIssueNativePrivateGrantLANTarget(t *testing.T) {
	address := "192.168.1.20:22"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request NativePrivateGrantRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.ServiceID != "svc_1" || request.ResourceKind != "machine_lan_service" {
			t.Fatalf("request=%+v err=%v", request, err)
		}
		writeData(w, http.StatusOK, map[string]any{
			"target":     map[string]any{"account_id": "usr_1", "user_id": "usr_1", "environment_id": "env_1", "machine_id": "machine_1", "access_session_id": "umas_1", "resource_kind": "machine_lan_service", "resource_id": "machine_1", "resource_generation": 2, "route_id": "tcp:22", "route_generation": 3, "target_generation": 4, "protocol": "tcp", "target_scheme": "tcp", "target_address": address, "cli_client_session_id": "session_cli", "installation_generation": 1, "boot_id": "boot_1", "policy_generation": 1, "announcement_generation": 1},
			"credential": "credential", "expires_at": time.Now().UTC().Add(time.Minute),
		})
	}))
	defer server.Close()
	request := NativePrivateGrantRequest{OperationID: "operation_native_1", ResourceKind: "machine_lan_service", ResourceID: "machine_1", RouteID: "tcp:22", Protocol: "tcp", ServiceID: "svc_1"}
	grant, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).IssueNativePrivateGrant(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if b := grant.binding(); b.UserID != "usr_1" || b.CLIClientSessionID != "session_cli" || b.AccessSessionID != "umas_1" || b.TargetAddress != address {
		t.Fatalf("binding lost its fences: %+v", b)
	}
	address = "169.254.169.254:22"
	if _, err := New(server.URL, config.Credential{AccessToken: "token"}, nil).IssueNativePrivateGrant(context.Background(), request); err == nil {
		t.Fatal("metadata target accepted")
	}
}
