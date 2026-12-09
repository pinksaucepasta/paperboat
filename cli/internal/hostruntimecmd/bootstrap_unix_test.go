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
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/bootstrap"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
)

func TestResolveUserShellUsesOverrideAndEnvironment(t *testing.T) {
	shell := filepath.Join(t.TempDir(), "shell")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	canonicalShell, err := filepath.EvalSymlinks(shell)
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveUserShell(t.Context(), shell, func(string) string { return "/bin/false" })
	if err != nil || got != canonicalShell {
		t.Fatalf("override shell=%q err=%v", got, err)
	}
	got, err = resolveUserShell(t.Context(), "", func(name string) string {
		if name == "SHELL" {
			return shell
		}
		return ""
	})
	if err != nil || got != canonicalShell {
		t.Fatalf("detected shell=%q err=%v", got, err)
	}
	if _, err := resolveUserShell(t.Context(), "relative-shell", nil); err == nil {
		t.Fatal("relative shell override was accepted")
	}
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
	if home != filepath.Clean(want) {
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

// Code review, 2026-10-27: login-shell discovery ran dscl/getent with no deadline even when $SHELL was usable,
// so a stalled directory service could hang setup.
func TestShellResolutionDoesNotWaitOnTheDirectoryWhenSHELLIsUsable(t *testing.T) {
	old := loginShellLookup
	t.Cleanup(func() { loginShellLookup = old })
	consulted := false
	loginShellLookup = func(ctx context.Context) string {
		consulted = true
		<-ctx.Done()
		return ""
	}
	if got, err := resolveUserShell(t.Context(), "", func(string) string { return "/bin/sh" }); err != nil || got == "" || consulted {
		t.Fatalf("shell=%q err=%v directory consulted=%v", got, err, consulted)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if got, err := resolveUserShell(ctx, "", func(string) string { return "" }); err != nil || got == "" || time.Since(started) > 2*time.Second {
		t.Fatalf("a blocked directory lookup was not bounded by ctx: shell=%q err=%v after %s", got, err, time.Since(started))
	}
}
