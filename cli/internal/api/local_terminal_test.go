package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// The server hears that this client starts the shell itself, never in which folder.
func TestSessionCreateSaysTheClientStartsItWithoutAFolder(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPost || r.URL.Path != "/v1/machines/machine_local/connection-descriptor" {
			t.Errorf("wrong target: %s %s", r.Method, r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !strings.Contains(string(body), `"create_session":{"client_starts":true,"idempotency_key":"create-key","name":"fresh"}`) {
			t.Errorf("request = %s, %v", body, err)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "test-only"}, server.Client())
	client.SetSourceMachineID("machine_local")
	if _, _, err := client.UserMachineConnectionDescriptorWithSessionCreate(context.Background(), "machine_local", "fresh", "create-key", true); err == nil {
		t.Fatal("authorization error lost")
	}
	if !called {
		t.Fatal("request not sent")
	}
}
