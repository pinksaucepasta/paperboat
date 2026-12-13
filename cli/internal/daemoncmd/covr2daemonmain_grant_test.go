package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// covR2DaemonMainGrantRecorder records every grant request the test server saw (handlers run off the test goroutine).
type covR2DaemonMainGrantRecorder struct {
	mu             sync.Mutex
	methods        []string
	paths          []string
	authorizations []string
	requests       []api.NativePrivateGrantRequest
	decodeErr      error
}

func (r *covR2DaemonMainGrantRecorder) snapshot() (methods, paths, authorizations []string, requests []api.NativePrivateGrantRequest, decodeErr error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.methods...), append([]string(nil), r.paths...),
		append([]string(nil), r.authorizations...), append([]api.NativePrivateGrantRequest(nil), r.requests...), r.decodeErr
}

// covR2DaemonMainGrantServer is a grant endpoint that always answers with a valid bound grant, so a call that
// wrongly reaches the server (a dropped refusal in IssueNativePrivateGrant) is visible as a recorded request.
func covR2DaemonMainGrantServer(expiresAt time.Time) (*httptest.Server, *covR2DaemonMainGrantRecorder) {
	recorder := &covR2DaemonMainGrantRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request api.NativePrivateGrantRequest
		decodeErr := json.NewDecoder(r.Body).Decode(&request)
		recorder.mu.Lock()
		recorder.methods = append(recorder.methods, r.Method)
		recorder.paths = append(recorder.paths, r.URL.Path)
		recorder.authorizations = append(recorder.authorizations, r.Header.Get("Authorization"))
		recorder.requests = append(recorder.requests, request)
		if recorder.decodeErr == nil {
			recorder.decodeErr = decodeErr
		}
		recorder.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"target":     map[string]any{"account_id": "usr_1", "user_id": "usr_1", "environment_id": "env_1", "machine_id": "machine_1", "access_session_id": "umas_1", "resource_kind": "machine_service", "resource_id": "machine_1", "resource_generation": 2, "route_id": "tcp:5432", "route_generation": 3, "target_generation": 4, "protocol": "tcp", "target_scheme": "tcp", "target_address": "127.0.0.1:5432", "cli_client_session_id": "session_cli", "installation_generation": 1, "boot_id": "boot_1", "policy_generation": 1, "announcement_generation": 1},
			"credential": "signed-native-private-credential", "expires_at": expiresAt,
		}})
	}))
	return server, recorder
}

func covR2DaemonMainGrantRequest() api.NativePrivateGrantRequest {
	return api.NativePrivateGrantRequest{OperationID: "operation_native_1", ResourceKind: "machine_service", ResourceID: "machine_1", RouteID: "tcp:5432", Protocol: "tcp"}
}

// covR2DaemonMainAuthSource is a sessionauth.Source over a temp profile store; with an empty access token the store
// holds no profile at all.
func covR2DaemonMainAuthSource(t *testing.T, issuer, accessToken string) *sessionauth.Source {
	t.Helper()
	dir := t.TempDir()
	store := config.ProfileStore{Path: dir, Secrets: config.FileSecretStore{Dir: filepath.Join(dir, "secrets")}}
	if accessToken != "" {
		expires := time.Now().Add(time.Hour)
		profile := config.Profile{Issuer: issuer, CLIClientSessionID: "cls_1", AccessExpiresAt: expires}
		if err := store.Save(profile, config.Credential{AccessToken: accessToken, RefreshToken: "refresh-token", ExpiresAt: expires}); err != nil {
			t.Fatal(err)
		}
	}
	return &sessionauth.Source{Store: store, Issuer: issuer}
}

// Without an auth source the issuer must fail closed: a named error, a zero grant, and no server call at all
// (a grant issued without a credential would be unauthenticated native private access).
func TestCovR2DaemonMainIssueNativePrivateGrantRefusesWithoutAuth(t *testing.T) {
	server, recorder := covR2DaemonMainGrantServer(time.Now().UTC().Add(time.Minute))
	defer server.Close()

	issuer := dynamicNativePrivateGrantIssuer{serverURL: server.URL}
	grant, err := issuer.IssueNativePrivateGrant(context.Background(), covR2DaemonMainGrantRequest())
	if err == nil || !strings.Contains(err.Error(), "native private access authentication is unavailable") {
		t.Fatalf("grant=%+v err=%v, want the unavailable-authentication refusal", grant, err)
	}
	if grant.Credential != "" || grant.Target.MachineID != "" {
		t.Fatalf("grant=%+v, want the zero grant", grant)
	}
	if methods, _, _, _, _ := recorder.snapshot(); len(methods) != 0 {
		t.Fatalf("server saw %v, want no request without an auth source", methods)
	}
}

// A credential error must short-circuit before any server call: the error is the credential failure (wrapping
// ErrNoCredentials for an empty store), never a silently unauthenticated grant request.
func TestCovR2DaemonMainIssueNativePrivateGrantRefusesWithoutCredential(t *testing.T) {
	server, recorder := covR2DaemonMainGrantServer(time.Now().UTC().Add(time.Minute))
	defer server.Close()

	issuer := dynamicNativePrivateGrantIssuer{serverURL: server.URL, auth: covR2DaemonMainAuthSource(t, server.URL, "")}
	grant, err := issuer.IssueNativePrivateGrant(context.Background(), covR2DaemonMainGrantRequest())
	var failure *sessionauth.CredentialFailure
	if !errors.As(err, &failure) || !errors.Is(err, config.ErrNoCredentials) {
		t.Fatalf("grant=%+v err=%v, want a CredentialFailure wrapping ErrNoCredentials", grant, err)
	}
	if grant.Credential != "" {
		t.Fatalf("grant=%+v, want the zero grant on a credential error", grant)
	}
	if methods, _, _, _, _ := recorder.snapshot(); len(methods) != 0 {
		t.Fatalf("server saw %v, want no request when the credential cannot be read", methods)
	}
}

// With a signed-in store each call fetches the credential afresh and sends it as the Bearer token with the
// caller's request; the server's grant comes back to the caller unchanged.
func TestCovR2DaemonMainIssueNativePrivateGrantUsesStoredCredentialPerCall(t *testing.T) {
	server, recorder := covR2DaemonMainGrantServer(time.Now().UTC().Add(time.Minute))
	defer server.Close()

	issuer := dynamicNativePrivateGrantIssuer{serverURL: server.URL, auth: covR2DaemonMainAuthSource(t, server.URL, "machine-token")}
	for call := 0; call < 2; call++ {
		grant, err := issuer.IssueNativePrivateGrant(context.Background(), covR2DaemonMainGrantRequest())
		if err != nil {
			t.Fatalf("call %d: %v", call, err)
		}
		if grant.Credential != "signed-native-private-credential" || grant.Target.MachineID != "machine_1" || grant.Target.TargetAddress != "127.0.0.1:5432" {
			t.Fatalf("call %d: grant=%+v, want the server's grant for machine_1", call, grant)
		}
	}
	methods, paths, authorizations, requests, decodeErr := recorder.snapshot()
	if decodeErr != nil {
		t.Fatalf("decode request: %v", decodeErr)
	}
	if len(methods) != 2 || methods[0] != http.MethodPost || methods[1] != http.MethodPost {
		t.Fatalf("methods=%v, want one POST per call", methods)
	}
	if len(paths) != 2 || paths[0] != "/v1/native-private-access/grants" || paths[1] != "/v1/native-private-access/grants" {
		t.Fatalf("paths=%v, want the native-private grants endpoint per call", paths)
	}
	if len(authorizations) != 2 || authorizations[0] != "Bearer machine-token" || authorizations[1] != "Bearer machine-token" {
		t.Fatalf("authorizations=%v, want the stored access token per call", authorizations)
	}
	for call, request := range requests {
		if request != covR2DaemonMainGrantRequest() {
			t.Fatalf("call %d: request=%+v, want the caller's request passed through", call, request)
		}
	}
}
