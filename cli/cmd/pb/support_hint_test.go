package main

import (
	"errors"
	"net"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

func TestClientOnlyFailureSaysHowToSendItsDetails(t *testing.T) {
	const ref = "support_598bfe61-4113-4390-b17c-a7a0c0bc1858"
	for _, tc := range []struct {
		name, message string
		server        bool
		want          string
	}{
		{"client-only failure", "Paperboat could not finish: installing failed", false,
			"Paperboat could not finish: installing failed. Support reference: " + ref + ". Run `pb bugreport` to send the details."},
		{"server-carried reference", "The server refused the request", true,
			"The server refused the request. Support reference: " + ref + "."},
		{"message already names it", "Failed (" + ref + ")", false, "Failed (" + ref + ")"},
		{"no reference", "Stopped.", false, "Stopped."},
	} {
		reference := ref
		if tc.name == "no reference" {
			reference = ""
		}
		if got := withSupportReference(tc.message, reference, tc.server); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
}

// A refusal and a network that does not answer end without a reference; a fault, and what only support can lift, have it.
func TestOnlyAFaultAsksForSupport(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"mistyped machine", resolver.ErrMachineNotFound, false},
		{"refused by the server", &api.APIError{Status: 403, Code: "forbidden"}, false},
		{"banned", &api.APIError{Status: 403, Code: "account_banned"}, true},
		{"the server's fault", &api.APIError{Status: 500, Code: "internal_error"}, true},
		{"no internet", &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}, false},
		{"unknown", errors.New("broken"), true},
	} {
		fault := errorreport.ProjectFault(t.Context(), "pb", "exec", "command", "command_failed", tc.err)
		if got := supportNeeded(classifyCommandFailure(tc.err), fault); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}
