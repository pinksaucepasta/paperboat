package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/tunnelrouterules"
)

func TestUnknownAndAmbiguousMachinesAreExplained(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("%w: %q", resolver.ErrMachineNotFound, "nosuchmachine"), "No machine has that name or ID. Run `pb machine list`"},
		{fmt.Errorf("%w: %q matches machine IDs a, b; use an exact ID", resolver.ErrMachineAmbiguous, "laptop"), "More than one machine has that name"},
	} {
		failure := classifyCommandFailure(tc.err)
		if failure.kind != commandRejected || !strings.Contains(commandFailureMessage(tc.err, failure), tc.want) {
			t.Fatalf("kind=%v message=%q err=%v", failure.kind, commandFailureMessage(tc.err, failure), tc.err)
		}
	}
}

// pb discover victus said to run pb bugreport, for a machine called victus-win (2026-12-26).
func TestAMistypedMachineIsAnsweredWithTheRightName(t *testing.T) {
	machines := []api.UserMachine{{ID: "m1", Alias: "victus-win"}, {ID: "m2", Alias: "homelab"}}
	for typed, want := range map[string]string{
		"Victus":    "Did you mean victus-win?",
		"homelba":   "Did you mean homelab?",
		"homelab-2": "Did you mean homelab?",
		"printer":   "Run `pb machine list` to see your machines.",
	} {
		_, err := resolveUserMachineIn(machines, typed)
		if message := commandFailureMessage(err, classifyCommandFailure(err)); !errors.Is(err, resolver.ErrMachineNotFound) || message != "No machine is called "+typed+". "+want {
			t.Errorf("message = %q, err = %v", message, err)
		}
	}
}

func TestSharedSessionAuthorityMismatchIsExplained(t *testing.T) {
	err := fmt.Errorf("%w: capabilities terminal,file_transfer,tunnel", resolver.ErrSharedSessionAuthority)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "shared session") || !strings.Contains(message, "Update Paperboat") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
}

// pb ssh doctor names the .ssh folder OpenSSH would not trust, why, and the fix, instead of "could not finish the
// command" (a Windows test VM 2026-11-11).
func TestUnsafeSSHFolderIsExplained(t *testing.T) {
	err := fmt.Errorf("managed OpenSSH configuration is not ready; rerun `pb login`: %w", &managedssh.UnsafeSSHPathError{Path: `C:\Users\me\.ssh`, Problem: `BUILTIN\Users can change it`})
	message := commandFailureMessage(err, classifyCommandFailure(err))
	for _, want := range []string{`C:\Users\me\.ssh`, `BUILTIN\Users can change it`, "icacls", "/setowner"} {
		if !strings.Contains(message, want) {
			t.Fatalf("message %q lacks %q", message, want)
		}
	}
}

// F8-16: a route rule the shared validator refuses shows its own message (the blocked header's name), not the generic one.
func TestRefusedRouteRuleNamesTheHeader(t *testing.T) {
	_, err := tunnelrouterules.Normalize(tunnelrouterules.Rules{RequestHeaders: []tunnelrouterules.HeaderRule{{Op: tunnelrouterules.OpSet, Name: "X-Forwarded-For", Value: "evil"}}})
	err = fmt.Errorf("update route: %w", err)
	failure := classifyCommandFailure(err)
	message := commandFailureMessage(err, failure)
	if failure.kind != commandRejected || !strings.Contains(message, "X-Forwarded-For") || strings.Contains(message, "could not finish") {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
}

// A command that cannot reach this computer's own service says so, not "could not finish the command" (G-07).
func TestLocalServiceUnavailableIsExplained(t *testing.T) {
	err := fmt.Errorf("pb exec: %w", errors.Join(localapi.ErrTransportUnavailable, errors.New("dial unix /run/user/1000/paperboat/daemon.sock: connect: no such file or directory")))
	if message := commandFailureMessage(err, classifyCommandFailure(err)); message != localServiceUnavailableMessage {
		t.Fatalf("message = %q", message)
	}
}

// A service that accepted the request but never answered is an expected, explained failure (issue #141), not
// "could not finish the command" reported as a bug.
func TestLocalServiceNotAnsweringIsExplained(t *testing.T) {
	err := fmt.Errorf("pb status: %w", errors.Join(localapi.ErrDaemonNotAnswering, &url.Error{Op: "Get", URL: "http://paperboat.local/v1/snapshot", Err: context.DeadlineExceeded}))
	failure := classifyCommandFailure(err)
	if message := commandFailureMessage(err, failure); failure.kind == commandUnexpected || message != localServiceNotAnsweringMessage {
		t.Fatalf("kind=%v message=%q", failure.kind, message)
	}
}
