package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// During maintenance every command says the server's sentence once, with its end and text, and nothing about an
// unreachable server, retrying or signing in.
func TestCommandsSayMaintenanceOnce(t *testing.T) {
	refusal := api.MaintenanceRefusal(http.StatusServiceUnavailable, maintenance.Code, map[string]any{
		"text": "We are moving the database.", "expected_end": "2999-01-01T12:00:00Z",
	})
	want := refusal.Error()
	if !strings.Contains(want, "We expect to be back around") || !strings.HasSuffix(want, "We are moving the database.") {
		t.Fatalf("refusal = %q", want)
	}
	local := &localapi.RemoteError{StatusCode: http.StatusServiceUnavailable, Code: maintenance.Code, Message: want}
	for name, test := range map[string]struct {
		err  error
		exit int // of a command that keeps its own
	}{
		"ls and status":      {err: refusal},
		"connect, server":    {err: fmt.Errorf("connect to %q: %w", "studio", refusal)},
		"connect, service":   {err: withTargetMachine(fmt.Errorf("connect to %q: %w", "studio", local), "studio")},
		"exec, server":       {err: execCommandFailure{cause: refusal, code: 255}, exit: 255},
		"exec, service":      {err: execCommandFailure{cause: local, code: 255}, exit: 255},
		"ssh, service":       {err: explainSSHDial("studio", local)},
		"ssh, server lookup": {err: fmt.Errorf("discover managed SSH domain: %w", refusal)},
	} {
		t.Run(name, func(t *testing.T) {
			failure := classifyCommandFailure(test.err)
			message := commandFailureMessage(test.err, failure)
			if strings.Count(message, want) != 1 {
				t.Fatalf("message = %q, want once %q", message, want)
			}
			for _, wrong := range []string{"unreachable", "try again", "retry", "pb login", "sign in"} {
				if strings.Contains(strings.ToLower(message), wrong) {
					t.Fatalf("message says %q: %q", wrong, message)
				}
			}
			if test.exit != 0 && presentedCommandExitCode(failure) != test.exit {
				t.Fatalf("exit = %d, want %d", presentedCommandExitCode(failure), test.exit)
			}
		})
	}
	for _, err := range []error{refusal, local} {
		if got := safeExecError(err); got != want {
			t.Fatalf("exec --json says %q", got)
		}
	}
}
