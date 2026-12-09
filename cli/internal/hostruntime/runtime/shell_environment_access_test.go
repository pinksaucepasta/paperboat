//go:build darwin || linux

package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/envinject"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/environmentkey"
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
		refusedHere  bool   // the renewal refusal is recorded in this machine's state (renewal-refused.json)
		keyRefusal   string // the recipient key registration answers 403 with this body instead

		unreachable bool
		wantCode    string
		wantKind    string
	}{
		{name: "403 forbidden", status: http.StatusForbidden, code: "forbidden", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessNoAccess},
		{name: "404 removed", status: http.StatusNotFound, code: "not_found_or_forbidden", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessRemoved},
		{name: "400 invalid_grant", status: http.StatusBadRequest, code: "invalid_grant", wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessRevoked},
		{name: "final 401", renewRefused: true, wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessUnauthorized},
		{name: "final 401 recorded, control down", status: http.StatusServiceUnavailable, refusedHere: true, wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessUnauthorized},
		{name: "403 team_entitlement_required", status: http.StatusForbidden, code: "team_entitlement_required", wantCode: envinject.LaunchNoticePending},
		{name: "403 team_sso_required", status: http.StatusForbidden, code: "team_sso_required", wantCode: envinject.LaunchNoticePending},
		{name: "403 without a code", status: http.StatusForbidden, wantCode: envinject.LaunchNoticePending},
		{name: "404 other", status: http.StatusNotFound, code: "not_found", wantCode: envinject.LaunchNoticePending},
		{name: "410", status: http.StatusGone, code: "user_machine_removed", wantCode: envinject.LaunchNoticePending},
		{name: "bare 401", status: http.StatusUnauthorized, code: "machine_identity_invalid", wantCode: envinject.LaunchNoticePending},
		{name: "503 server down", status: http.StatusServiceUnavailable, code: "authorization_unavailable", wantCode: envinject.LaunchNoticePending},
		{name: "500", status: http.StatusInternalServerError, code: "internal_error", wantCode: envinject.LaunchNoticePending},
		{name: "other 400", status: http.StatusBadRequest, code: "validation_failed", wantCode: envinject.LaunchNoticePending},
		{name: "pending", status: http.StatusConflict, code: "environment_unconfigured", wantCode: envinject.LaunchNoticePending},
		{name: "unreachable", unreachable: true, wantCode: envinject.LaunchNoticeOffline},
		{name: "key 403 forbidden", keyRefusal: `{"error":{"code":"forbidden"}}`, wantCode: envinject.ShellEnvironmentAccessEnded, wantKind: envinject.AccessNoAccess},
		{name: "key 403 forbidden, oversized body", keyRefusal: `{"error":{"code":"forbidden"},"pad":"` + strings.Repeat("x", 5000) + `"}`, wantCode: envinject.LaunchNoticePending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registration := layerRegistration(t)
			registration.AccountID = "account_1"
			root := filepath.Join(t.TempDir(), "runtime")
			if tc.refusedHere {
				refuseRenewalInState(t, root)
			}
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
				if r.URL.Path == "/v1/environment/hosts/machine_1/key" && tc.keyRefusal != "" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(tc.keyRefusal))
					return
				}
				if r.URL.Path == "/v1/environment/hosts/machine_1/key" {
					writeLayerRecipientRegistrationResponse(t, w, r, credentials, registration, material.Generation, public[:])
					return
				}
				w.WriteHeader(tc.status)
				if tc.code != "" { // a proxy's refusal has no Paperboat error body
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": tc.code, "message": "refused"}})
				}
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

// refuseRenewalInState enrolls a runtime identity into root, as pairing does, and records in the file the renewal
// writes (renewal-refused.json) that Paperboat refused renewing that credential for good.
func refuseRenewalInState(t *testing.T, root string) {
	t.Helper()
	const credential = "identity-credential-0123456789012345"
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"helper_id":"helper_1","machine_id":"machine_1","environment_id":"env_1","credential":"` + credential + `","expires_at":"2099-01-01T00:00:00Z"}}`))
	}))
	defer server.Close()
	client, err := enrollment.NewClient(server.Client().Transport, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enroll(context.Background(), enrollment.Config{ControlURL: server.URL + "/control", StateRoot: root, EnrollmentCredential: strings.Repeat("g", 32)}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(credential))
	body, _ := json.Marshal(map[string]string{"helper_id": "helper_1", "credential_sha256": hex.EncodeToString(sum[:])})
	if err := os.WriteFile(filepath.Join(root, "renewal-refused.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	if !enrollment.RenewalRefused(root, time.Now().UTC()) {
		t.Fatal("the recorded renewal refusal is not read back")
	}
}

// switchableCredentials is a machine credential whose renewal Paperboat refuses for good while refused is set.
type switchableCredentials struct {
	*layerTestCredentials
	refused *atomic.Bool
}

func (c switchableCredentials) Token(ctx context.Context) (string, error) {
	if c.refused.Load() {
		return "", fmt.Errorf("renew the machine credential: %w", enrollment.ErrRenewalRefused)
	}
	return c.layerTestCredentials.Token(ctx)
}

// A final refusal is an answer the runtime keeps: the shell cache serves it again within its TTL, and while
// Paperboat is unreachable afterwards the kept refusal is served, never the good answer from before it. The next
// good answer replaces it.
func TestShellEnvironmentKeepsAFinalRefusalUntilAGoodAnswer(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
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
	if err := source.(environmentkey.LayerGenesisMarker).EstablishLayerGenesis(); err != nil {
		t.Fatal(err)
	}
	credentials := &layerTestCredentials{token: "test-token", proof: []byte("machine-proof")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/environment/hosts/machine_1/key" {
			writeLayerRecipientRegistrationResponse(t, w, r, credentials, registration, material.Generation, public[:])
			return
		}
		bundle := api.VaultLayerContext{WorkspaceID: "personal", ActorAccountID: "account_1", MachineID: registration.MachineID, Layers: []api.VaultLayerDelivery{}, Recipient: api.VaultLayerRecipient{RecipientAccount: registration.AccountID, MachineID: registration.MachineID, InstallationGeneration: uint64(registration.InstallationGeneration), HostKeyGeneration: material.Generation, HostPublic: base64.RawURLEncoding.EncodeToString(public[:])}}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": bundle})
	}))
	defer server.Close()
	var refused, offline atomic.Bool
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if offline.Load() {
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}
		}
		return server.Client().Transport.RoundTrip(r)
	})
	identity := switchableCredentials{credentials, &refused}
	service := newLayerEnvironmentService(root, layerServiceURL(t, server.URL), transport, registration, identity, identity)
	handler := newShellEnvironmentHandler(service, "local-token").(*shellEnvironmentHandler)
	now := time.Unix(1000, 0)
	handler.now = func() time.Time { return now }
	ask := func(step, want string) {
		t.Helper()
		response := serveShellEnvironment(handler, "local-token", `{"workspace_id":"personal","account_id":"account_1"}`)
		var envelope struct {
			Error *struct {
				Code string `json:"code"`
				Kind string `json:"kind"`
			} `json:"error"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &envelope)
		got := "values"
		if envelope.Error != nil {
			got = envelope.Error.Code + "/" + envelope.Error.Kind
		}
		if got != want {
			t.Fatalf("%s: answer %d %q, want %s", step, response.Code, got, want)
		}
	}
	const ended = envinject.ShellEnvironmentAccessEnded + "/" + envinject.AccessUnauthorized
	later := func() { now = now.Add(shellEnvironmentTTL + time.Second) }
	ask("first good answer", "values")
	refused.Store(true)
	later()
	ask("renewal refused for good", ended)
	refused.Store(false)
	ask("again within the shell cache", ended)
	offline.Store(true)
	later()
	ask("Paperboat unreachable after the refusal", ended)
	offline.Store(false)
	later()
	ask("the next good answer", "values")
	offline.Store(true)
	later()
	ask("unreachable after the good answer", "values")
}

// A records page refusal is per layer source (404 not_found_or_forbidden for a deleted source, 403 forbidden for one
// team scope), so the real VaultRecordPage keeps it a pending delivery, never a final refusal for the machine.
func TestVaultRecordPageRefusalsStayPending(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{http.StatusNotFound, "not_found_or_forbidden"}, {http.StatusForbidden, "forbidden"}, {http.StatusBadRequest, "invalid_grant"}} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": tc.code}})
		}))
		credentials := &layerTestCredentials{token: "test-token", proof: []byte("machine-proof")}
		service := newLayerEnvironmentService(t.TempDir(), layerServiceURL(t, server.URL), server.Client().Transport, layerRegistration(t), credentials, credentials)
		binding, _ := envinject.LaunchContextFrom(envinject.WithLaunchContext(context.Background(), "personal", "account_1"))
		_, err := service.VaultRecordPage(context.Background(), binding, api.VaultLayerSource{VaultLayerCoordinate: api.VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "account", OwnerID: "account_1"}}, 0, 1, "")
		server.Close()
		response := httptest.NewRecorder()
		WriteShellEnvironmentFailure(response, &envinject.DeliveryError{Cause: err})
		if err == nil || !strings.Contains(response.Body.String(), `"`+envinject.LaunchNoticePending+`"`) {
			t.Fatalf("%d %s: %v answered %s", tc.status, tc.code, err, response.Body.String())
		}
	}
}
