package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// pb login's pairing does not ask to confirm the account managed SSH trusts when the user has just approved it in the
// browser: it gets the signed-in account's flags (hostruntimecmd.LoginOwnerArguments decides when).
func TestPairLoginEnrollmentPassesTheSignedInAccount(t *testing.T) {
	stateRoot := covEnrollPairState(t)
	covEnrollTrustReady(t)
	original := loginOwnerArguments
	t.Cleanup(func() { loginOwnerArguments = original })
	var asked string
	loginOwnerArguments = func(accountID string) []string { asked = accountID; return []string{"--yes", "--account", accountID} }
	var captured []string
	covEnrollPairExecute(t, func(_ context.Context, args []string, _ io.Reader, _, _ io.Writer) int {
		captured = slices.Clone(args)
		covEnrollSaveRegistration(t, stateRoot, "machine_new")
		return 0
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	var out, errOut bytes.Buffer
	enrollment := &config.LoginEnrollment{BootstrapToken: "one-shot-token", WorkspaceID: "personal",
		ExpiresAt: time.Now().Add(10 * time.Minute), AccountID: "user_signed_in"}
	if err := pairLoginEnrollment(covEnrollPairCommand(t, ctx, &out, &errOut), "https://api.example.test", enrollment); err != nil {
		t.Fatalf("pair login enrollment: %v", err)
	}
	if asked != "user_signed_in" || !slices.Equal(captured[len(captured)-3:], []string{"--yes", "--account", "user_signed_in"}) {
		t.Fatalf("asked for %q, bootstrap args %v; want the signed-in account's --yes --account", asked, captured)
	}
}
