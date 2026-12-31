package bootstrap

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A taken machine name is its own outcome (from the code only; the response body stays private).
func TestPairingRefusalsKeepTheServerReason(t *testing.T) {
	for _, tc := range []struct {
		code, message string
		check         func(error) bool
	}{
		{"machine_name_conflict", "A service named studio already exists. Choose another name.", func(err error) bool {
			var holder NameHolder
			return errors.Is(err, ErrMachineNameTaken) && errors.As(err, &holder) && holder.Sentence == "A service named studio already exists. Choose another name." && !strings.Contains(err.Error(), "studio")
		}},
		{"machine_identity_conflict", "This machine identity belongs to another account.", func(err error) bool { return errors.Is(err, ErrMachineOtherAccount) }},
		{"team_sso_required", "This team requires signing in through your company's SSO.", func(err error) bool { return errors.Is(err, ErrTeamSSORequired) }},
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
