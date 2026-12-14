//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
)

// stubPairingInstalled answers the pairingInstalled probe for one test and restores the real one after.
// (Report §4 T3: the package-wide init() fake always answered installed, leaving installForPairing's
// not-installed branch with zero coverage; tests stub per-test instead, so none runs a real privileged install.)
func stubPairingInstalled(t testing.TB, installed bool, err error) {
	t.Helper()
	previous := pairingInstalled
	t.Cleanup(func() { pairingInstalled = previous })
	pairingInstalled = func() (bool, error) { return installed, err }
}

// A pairing on a machine with no service yet installs it with the running binary; an installed machine keeps its
// service untouched, and a probe error stops before any install. The not-installed case forces NoSystemd=false
// and an invalid control URL, so InstallRunningBinary refuses at its server-address validation — proving the
// dispatch reached it — without sudo, a copy, or a service.
func TestInstallForPairingInstallsWhenNotInstalled(t *testing.T) {
	previousNoSystemd := NoSystemd
	t.Cleanup(func() { NoSystemd = previousNoSystemd })
	NoSystemd = func() bool { return false }
	const invalidServer = "http://169.254.0.1:9" // non-loopback http: ValidControlURL refuses before any privileged step

	t.Run("installed machine keeps its service", func(t *testing.T) {
		stubPairingInstalled(t, true, nil)
		if err := installForPairing(t.Context(), invalidServer); err != nil {
			t.Fatalf("installed pairing: %v, want no install attempted", err)
		}
	})
	t.Run("not installed dispatches to InstallRunningBinary", func(t *testing.T) {
		stubPairingInstalled(t, false, nil)
		err := installForPairing(t.Context(), invalidServer)
		if err == nil || !strings.Contains(err.Error(), "server address") {
			t.Fatalf("not-installed pairing: %v, want InstallRunningBinary's control-URL refusal (dispatch reached the install)", err)
		}
	})
	t.Run("probe error propagates before installing", func(t *testing.T) {
		probe := errors.New("install probe failed")
		stubPairingInstalled(t, false, probe)
		if err := installForPairing(t.Context(), invalidServer); !errors.Is(err, probe) {
			t.Fatalf("probe error: %v, want %v", err, probe)
		}
	})
}

func TestCanonicalUserHomeAndRemovedWorkspaceOverride(t *testing.T) {
	home, err := canonicalUserHome()
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// The workspace root is the home with links resolved (macOS root: /var/root is /private/var/root), which
	// ValidateWorkspace requires; the session's HOME is set from the account entry elsewhere.
	if want, err = filepath.EvalSymlinks(want); err != nil {
		t.Fatal(err)
	}
	if home != want {
		t.Fatalf("home=%q want=%q", home, want)
	}
	if err := runBootstrap(context.Background(), []string{"--workspace", t.TempDir()}, strings.NewReader(""), io.Discard, io.Discard); err == nil {
		t.Fatal("removed workspace override was accepted")
	}
}

func TestReportInstallationFailureUsesSignedPersistedIdentity(t *testing.T) {
	stateRoot := enrolledStateRoot(t, "helper_failure", "env_failure")
	var received bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machine-installation-failures" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer identity-") || r.Header.Get("X-Paperboat-Machine-Proof") == "" {
			t.Errorf("request path=%q auth=%q proof=%q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Paperboat-Machine-Proof"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		received = true
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	material := bootstrap.Material{PairingID: "ume_failure", EnvironmentID: "env_failure", HelperID: "helper_failure", ControlURL: server.URL}
	if err := reportInstallationFailureWithClient(context.Background(), material, stateRoot, "service_install", server.Client()); err != nil {
		t.Fatal(err)
	}
	if !received {
		t.Fatal("failure report was not received")
	}
}

func TestReportArtifactFailureUsesOneTimeEnrollmentCredential(t *testing.T) {
	var received bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/machine-installation-failures" || r.Header.Get("Authorization") != "Bearer one-time-enrollment" || r.Header.Get("X-Paperboat-Machine-Proof") != "" {
			t.Errorf("request path=%q auth=%q proof=%q", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("X-Paperboat-Machine-Proof"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		received = true
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	material := bootstrap.Material{PairingID: "ume_artifact", EnvironmentID: "env_artifact", HelperID: "helper_artifact", EnrollmentID: "henr_artifact", EnrollmentCredential: "one-time-enrollment", ControlURL: server.URL}
	if err := reportInstallationFailureWithEnrollmentCredentialClient(context.Background(), material, "artifact_verification", server.Client()); err != nil {
		t.Fatal(err)
	}
	if !received {
		t.Fatal("artifact failure report was not received")
	}
}

func TestRemoveNewEnrollmentCredentialsPreservesDurableState(t *testing.T) {
	stateRoot := enrolledStateRoot(t, "helper_cleanup", "env_cleanup")
	durable := filepath.Join(stateRoot, "sessions.db")
	if err := os.WriteFile(durable, []byte("durable"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := removeNewEnrollmentCredentials(stateRoot); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runtime-identity.json"} {
		if _, err := os.Lstat(filepath.Join(stateRoot, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("credential %s remains: %v", name, err)
		}
	}
	if body, err := os.ReadFile(durable); err != nil || string(body) != "durable" {
		t.Fatalf("durable state changed: body=%q err=%v", body, err)
	}
}

func enrolledStateRoot(t *testing.T, helperID, environmentID string) string {
	t.Helper()
	root := t.TempDir()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": enrollment.RuntimeIdentity{HelperID: helperID, MachineID: "machine_" + environmentID, EnvironmentID: environmentID, Credential: "identity-" + strings.Repeat("x", 40), ExpiresAt: time.Now().UTC().Add(time.Hour)}})
	}))
	defer server.Close()
	client, err := enrollment.NewClient(server.Client().Transport, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enroll(context.Background(), enrollment.Config{ControlURL: server.URL, StateRoot: root, EnrollmentCredential: strings.Repeat("e", 40)}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestFailedInstallationReportPreservesRecoveryCredential(t *testing.T) {
	root := enrolledStateRoot(t, "helper_preserve", "env_preserve")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusConflict) }))
	defer server.Close()
	material := bootstrap.Material{ControlURL: server.URL, HelperID: "helper_preserve", EnvironmentID: "env_preserve", PairingID: "ume_preserve"}
	err := failBootstrapInstallation(context.Background(), errors.New("not ready"), material, root, "service_readiness")
	status := structuralHTTPStatus(err)
	if err == nil || status != http.StatusConflict {
		t.Fatalf("failure report = %v", err)
	}
	if _, err := enrollment.LoadRuntimeIdentityForRenewal(root, time.Now().UTC()); err != nil {
		t.Fatalf("recovery credential removed: %v", err)
	}
}

func structuralHTTPStatus(err error) int {
	var status interface{ DiagnosticStatus() int }
	if errors.As(err, &status) {
		return status.DiagnosticStatus()
	}
	return 0
}

// After enrollment the pairing restarts paperboatd's host child, brings the machine online and waits for host_ready;
// a refused restart fails.
func TestRestartEnrolledHostWaitsForHostReady(t *testing.T) {
	old := adminCall
	t.Cleanup(func() { adminCall = old })
	stateRoot := t.TempDir()
	var ops []string
	statuses := 0
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		ops = append(ops, string(request.Op))
		if request.Op == adminapi.OpStatus {
			statuses++
			if statuses == 1 {
				writeServerHeartbeat(t, stateRoot, 1) // the server sees the new host online; it is not ready yet
			}
			result, _ := json.Marshal(adminapi.Status{HostReady: statuses == 2})
			return adminapi.Response{OK: true, Result: result}, nil
		}
		return adminapi.Response{OK: true}, nil
	}
	if err := restartEnrolledHost(t.Context(), stateRoot); err != nil {
		t.Fatal(err)
	}
	// OpOnline: a new enrollment ends `pb service stop` (S5: a stopped, revoked machine signs in again).
	if strings.Join(ops, ",") != string(adminapi.OpRestartHost+","+adminapi.OpOnline+","+adminapi.OpStatus+","+adminapi.OpStatus) {
		t.Fatalf("ops = %v", ops)
	}
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{}, &adminapi.Error{Code: adminapi.CodeFailed, Message: "refused"}
	}
	if err := restartEnrolledHost(t.Context(), stateRoot); err == nil || !strings.Contains(err.Error(), "restarting the Paperboat host") {
		t.Fatalf("refused restart: %v", err)
	}
}
