package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// G-54: pb exec on a computer with no sign-in refuses with the sign-in step, not "Remote execution did not finish".
func TestExecSignedOutNamesTheSignInStep(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		_, configPath := localDaemonReadinessTestConfig(t, false)
		isolateCommandCredentialLocation(t, t.TempDir()) // xdg caches its config home at start
		args := []string{"--config", configPath, "--no-customization", "exec", "target"}
		if jsonOutput {
			args = append(args, "--json")
		}
		args = append(args, "--", "true")
		var stdout, stderr bytes.Buffer
		code := run(t.Context(), args, &stdout, &stderr)
		message := stderr.String()
		if jsonOutput {
			var event struct {
				ErrorCode string `json:"error_code"`
				Detail    string `json:"detail"`
			}
			if err := json.Unmarshal(stdout.Bytes(), &event); err != nil {
				t.Fatalf("stdout=%q: %v", stdout.String(), err)
			}
			if event.ErrorCode != "authentication_required" {
				t.Errorf("error_code=%q", event.ErrorCode)
			}
			message = event.Detail
		}
		if code != 255 || !strings.Contains(message, "`pb login`") || !strings.Contains(message, "sign") || strings.Contains(message, "did not finish") {
			t.Errorf("json=%t code=%d message=%q", jsonOutput, code, message)
		}
	}
}

// A sign-in whose secret is gone is the same refusal.
func TestExecMissingSignInSecretNamesTheSignInStep(t *testing.T) {
	err := &sessionauth.CredentialFailure{Cause: config.ErrSecretNotFound}
	if got := safeExecError(err); !strings.Contains(got, "`pb login`") || strings.Contains(got, "did not finish") {
		t.Fatalf("safeExecError = %q", got)
	}
}
