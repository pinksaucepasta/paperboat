package main

import (
	"net/url"
	"strings"
	"testing"
)

type temporaryTestTimeout struct{}

func (temporaryTestTimeout) Error() string   { return "Client.Timeout exceeded while awaiting headers" }
func (temporaryTestTimeout) Timeout() bool   { return true }
func (temporaryTestTimeout) Temporary() bool { return true }

// team_two_account.py on a test Mac 2026-11-05: the local daemon did not answer the owner-session lease of
// `pb tunnel <port> --background` within its two 5 s attempts while the Mac was overloaded, and the CLI said
// only "Paperboat could not finish the command". The message names the local service and what to do.
func TestTemporaryOwnerSessionFailureNamesTheLocalService(t *testing.T) {
	err := temporaryFailure(ErrTemporaryOwnerSessionUnavailable.Error(), ErrTemporaryOwnerSessionUnavailable,
		&url.Error{Op: "Post", URL: "http://127.0.0.1:1/v1/tunnel/owner-sessions", Err: temporaryTestTimeout{}})
	message := commandFailureMessage(err, classifyCommandFailure(err))
	if !strings.Contains(message, "local Paperboat service") || !strings.Contains(message, "pb doctor") || strings.Contains(message, "could not finish the command") {
		t.Fatalf("message = %q", message)
	}
}
