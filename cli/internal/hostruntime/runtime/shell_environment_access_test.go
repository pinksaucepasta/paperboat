//go:build darwin || linux

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
)

// refusedRenewalCredentials is a machine credential whose renewal the server refused for good (a 401 the renewal
// could not fix): every Token call fails with that answer.
type refusedRenewalCredentials struct{ *layerTestCredentials }

func (refusedRenewalCredentials) Token(context.Context) (string, error) {
	return "", fmt.Errorf("renew the machine credential: %w", enrollment.ErrRenewalRefused)
}

// P-21: the shell environment pb env run/hook/load ask passes Paperboat's final refusal through as a typed code
// (environment_access_ended + kind) from the control plane's answer to the real layer service; an outage, a 5xx, a
// bare 401 the next renewal may fix, or a pending delivery stays a delivery that may still come.
func TestShellEnvironmentPassesTheServersFinalRefusalThrough(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	for _, tc := range []struct {
		name         string
		status       int // the control plane's answer to the layers request
		code         string
		renewRefused bool
		unreachable  bool
		wantCode     string
		wantKind     string
	}{
		{name: "403 no access", status: http.StatusForbidden, code: "forbidden", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessNoAccess},
		{name: "410 removed", status: http.StatusGone, code: "user_machine_removed", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessRemoved},
		{name: "400 invalid_grant", status: http.StatusBadRequest, code: "invalid_grant", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessRevoked},
		{name: "final 401", renewRefused: true, wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessUnauthorized},
		{name: "bare 401", status: http.StatusUnauthorized, code: "machine_identity_invalid", wantCode: envinject.LaunchNoticePending},
		{name: "503 server down", status: http.StatusServiceUnavailable, code: "authorization_unavailable", wantCode: envinject.LaunchNoticePending},
		{name: "500", status: http.StatusInternalServerError, code: "internal_error", wantCode: envinject.LaunchNoticePending},
		{name: "other 400", status: http.StatusBadRequest, code: "validation_failed", wantCode: envinject.LaunchNoticePending},
		{name: "pending", status: http.StatusConflict, code: "environment_unconfigured", wantCode: envinject.LaunchNoticePending},
		{name: "unreachable", unreachable: true, wantCode: envinject.LaunchNoticeOffline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registration := layerRegistration(t)
			registration.AccountID = "account_1"
			root := filepath.Join(t.TempDir(), "runtime")
			source, err := productionEnvironmentKeySourceForState(root, registration)
			if err != nil {
				t.Fatal(err)
			}
			material, err := source.Load(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer material.Destroy()
			public, err := material.Public()
			if err != nil {
				t.Fatal(err)
			}
			credentials := &layerTestCredentials{token: "test-token", proof: []byte("machine-proof")}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/environment/hosts/machine_1/key" {
					writeLayerRecipientRegistrationResponse(t, w, r, credentials, registration, material.Generation, public[:])
					return
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": tc.code, "message": "refused"}})
			}))
			defer server.Close()
			var identity managedSSHIdentitySource = credentials
			if tc.renewRefused {
				identity = refusedRenewalCredentials{credentials}
			}
			service := newLayerEnvironmentService(root, layerServiceURL(t, server.URL), server.Client().Transport, registration, identity, identity)
			if tc.unreachable {
				server.Close()
			}
			handler := newShellEnvironmentHandler(service, "local-token")
			response := serveShellEnvironment(handler, "local-token", `{"workspace_id":"personal","account_id":"account_1"}`)
			var envelope struct {
				Error *struct {
					Code string `json:"code"`
					Kind string `json:"kind"`
				} `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || envelope.Error == nil {
				t.Fatalf("answer %d %q: %v", response.Code, response.Body.String(), err)
			}
			if envelope.Error.Code != tc.wantCode || envelope.Error.Kind != tc.wantKind {
				t.Fatalf("answer %d code %q kind %q, want %q %q", response.Code, envelope.Error.Code, envelope.Error.Kind, tc.wantCode, tc.wantKind)
			}
		})
	}
}
