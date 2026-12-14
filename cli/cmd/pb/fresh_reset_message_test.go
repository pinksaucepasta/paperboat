package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// Review of b1e57bd05: "credentials were retained" is true only when the reset failed before user state was removed
// (paperboatd answers state_kept); a reset that fails at a later step must not tell the user their credentials were
// kept. Either way the message names the step paperboatd reported, never only "incomplete".
func TestFailedResetSaysCredentialsWereRetainedOnlyWhenServiceTerminationFailed(t *testing.T) {
	original := resetAdminDo
	t.Cleanup(func() { resetAdminDo = original })
	for _, tc := range []struct {
		name     string
		answer   *adminapi.Error
		retained bool
	}{
		{"host child does not stop", &adminapi.Error{Code: adminapi.CodeStateKept, Message: "stopping the host child failed: still running; " + adminapi.ErrStateKept.Error()}, true},
		{"service fails after the wipe", &adminapi.Error{Code: adminapi.CodeFailed, Message: "starting the sessions child failed"}, false},
	} {
		// The production path: adminclient's Escalator wraps the service's answer (adminapi.Call's *adminapi.Error).
		resetAdminDo = adminclient.Escalator{Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
			return adminapi.Response{Code: tc.answer.Code, Error: tc.answer.Message}, tc.answer
		}}.Do
		command := &cobra.Command{}
		command.SetContext(context.Background())
		err := runFreshEnrollmentCleanup(command)
		if err == nil {
			t.Fatalf("%s: cleanup succeeded", tc.name)
		}
		step, _, _ := strings.Cut(tc.answer.Message, ":")
		for name, message := range map[string]string{
			"text": commandFailureMessage(err, classifyCommandFailure(err)),
			"json": classifyCLIJSONError(err).Message,
		} {
			if !strings.Contains(message, step) {
				t.Errorf("%s %s: message does not name the step %q: %q", tc.name, name, step, message)
			}
			if got := strings.Contains(message, "retained"); got != tc.retained {
				t.Errorf("%s %s: mentions retained credentials = %v, want %v: %q", tc.name, name, got, tc.retained, message)
			}
		}
	}
}

func TestFreshResetNamesAnUncleanEnrollmentTokenFilePath(t *testing.T) {
	hostname, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	clean := freshResetTokenFile(t)
	unclean := filepath.Dir(clean) + "//" + filepath.Base(clean)
	command := freshEnrollmentResetCommand()
	command.SetArgs([]string{"--confirmation", "RESET PAPERBOAT", "--hostname", hostname, "--enrollment-token-file", unclean, "--json"})
	err = command.Execute()
	if err == nil {
		t.Fatal("reset accepted a token file path with a repeated slash")
	}
	for name, message := range map[string]string{
		"text": commandFailureMessage(err, classifyCommandFailure(err)),
		"json": classifyCLIJSONError(err).Message,
	} {
		if !strings.Contains(message, "enrollment token file") || !strings.Contains(message, "repeated slashes") || !strings.Contains(message, "other accounts cannot change") || !strings.Contains(message, "512 bytes") || !strings.Contains(message, "Windows") {
			t.Errorf("%s message does not name the token file path: %q", name, message)
		}
	}
}
