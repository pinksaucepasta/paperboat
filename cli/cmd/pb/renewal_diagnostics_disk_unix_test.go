//go:build !windows

package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
)

// G-32 rehearsals: renewal attempts left a backoff file but no line in the host's diagnostics. This drives the real
// renewal path (enrollment, a due renewal, a request that fails before the server) through the process logger into
// an on-disk recorder and reads the events file back.
func TestRealRenewalAttemptLandsInTheEventsFile(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/helper-enrollments" {
			http.NotFound(w, r)
			return
		}
		// Expires inside RenewBefore: the next Token is a due renewal (reason expiry).
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"helper_id": "hlp_1", "machine_id": "machine_1", "environment_id": "env_1", "credential": "initial-helper-credential-012345678901234567890", "expires_at": now.Add(5 * time.Minute)}})
	}))
	defer server.Close()
	root := t.TempDir()
	if err := os.Chmod(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := identity.Open(identity.Config{StateRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRegistration(identity.Registration{ServerURL: server.URL, MachineID: "machine_1", EnvironmentID: "env_1", PublicKeyID: store.Current().ID, PublicIdentityKey: "public", InboxPath: filepath.Join(root, "inbox"), InstallationGeneration: 1, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	client, _ := enrollment.NewClient(server.Client().Transport, time.Second)
	if _, err := client.Enroll(context.Background(), enrollment.Config{ControlURL: server.URL, StateRoot: root, EnrollmentCredential: "grant-credential-012345678901234567890"}); err != nil {
		t.Fatal(err)
	}

	directory := filepath.Join(t.TempDir(), "diagnostics")
	recorder, err := diagnostics.NewRecorder(diagnostics.DiskConfig{Directory: directory, OwnerUID: os.Geteuid()})
	if err != nil {
		t.Fatal(err)
	}
	previous := slog.Default()
	slog.SetDefault(slog.New(processDiagnosticHandler{recorder: recorder, component: "paperboat-daemon"}))
	defer slog.SetDefault(previous)

	// Nothing listens on port 1: the renewal fails locally (connect), as on the rehearsal host.
	source, err := enrollment.NewRenewingTokenSource(enrollment.RenewingTokenConfig{ControlURL: "https://127.0.0.1:1", StateRoot: root, Transport: http.DefaultTransport.(*http.Transport).Clone(), Timeout: 5 * time.Second, OperationID: func() (string, error) { return "op_renew_disk_01", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := source.Token(context.Background()); err == nil {
		t.Fatal("renewal unexpectedly succeeded")
	}
	if err := recorder.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatal(err)
	}
	segments, _ := filepath.Glob(filepath.Join(directory, "events-*.ndjson"))
	var attempt, failed map[string]string
	for _, segment := range segments {
		raw, err := os.ReadFile(segment)
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var event struct {
				Fields map[string]string `json:"fields"`
			}
			if json.Unmarshal([]byte(line), &event) != nil || !strings.Contains(event.Fields["source_function"], "enrollment") {
				continue
			}
			if event.Fields["error_class"] != "" {
				failed = event.Fields
			} else if event.Fields["reason"] != "" {
				attempt = event.Fields
			}
		}
	}
	if attempt["reason"] != "expiry" || attempt["after_backoff"] != "false" || attempt["first_in_process"] == "" {
		t.Errorf("attempt event in %v: %v", segments, attempt)
	}
	if failed["reason"] != "expiry" || failed["error_class"] != "connect" || failed["caller_canceled"] != "false" {
		t.Errorf("local failure event in %v: %v", segments, failed)
	}
}
