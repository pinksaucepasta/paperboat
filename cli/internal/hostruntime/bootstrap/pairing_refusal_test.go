package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
)

// A taken machine name is its own outcome; any other refusal keeps the server's reason (never only a status).
func TestPairingRefusalsKeepTheServerReason(t *testing.T) {
	for _, tc := range []struct {
		code, message string
		check         func(error) bool
	}{
		{"machine_name_conflict", "A machine with this alias already exists in this ownership scope. Choose another alias.", func(err error) bool { return errors.Is(err, ErrMachineNameTaken) }},
		{"something_new", "Pairing is paused for this workspace.", func(err error) bool {
			var refusal *ServerRefusal
			return errors.As(err, &refusal) && refusal.Code == "something_new" && refusal.Error() == "Pairing is paused for this workspace."
		}},
	} {
		t.Run(tc.code, func(t *testing.T) {
			workspace, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(writer).Encode(map[string]any{"error": map[string]string{"code": tc.code, "message": tc.message}})
			}))
			defer server.Close()
			config := Config{ServerURL: server.URL, EnrollmentToken: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP", Alias: "Studio", WorkspaceRoot: workspace,
				Verifier: "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOP", PublicIdentityKey: testPublicIdentityKey, SSHUser: "developer", SSHPort: 22, HTTP: server.Client()}
			_, err = CreatePairing(context.Background(), config)
			if err == nil || !tc.check(err) {
				t.Fatalf("CreatePairing error = %v", err)
			}
		})
	}
}
