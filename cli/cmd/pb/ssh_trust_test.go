package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/spf13/cobra"
)

// pb ssh trust binds only the signed-in account, only from an elevated terminal on Windows, and only after a person
// confirmed its email (or named its exact id with --yes).
func TestSSHTrustBindsOnlyTheConfirmedAccountFromAnElevatedTerminal(t *testing.T) {
	windows, elevated, account, do := sshTrustWindows, sshTrustElevated, sshTrustAccount, adminDo
	t.Cleanup(func() { sshTrustWindows, sshTrustElevated, sshTrustAccount, adminDo = windows, elevated, account, do })
	var sent []adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request)
		return adminapi.Response{OK: true}, nil
	}
	sshTrustAccount = func(context.Context, *cobra.Command) (api.Me, error) {
		return api.Me{ID: "user_1", Email: "ada@example.test"}, nil
	}
	run := func(args ...string) error {
		command := sshTrustCommand()
		command.SetArgs(args)
		command.SetOut(&bytes.Buffer{})
		command.SetErr(&bytes.Buffer{})
		return command.ExecuteContext(t.Context())
	}
	sshTrustWindows, sshTrustElevated = false, func() bool { return true }
	if err := run("--yes", "--account", "user_1"); err == nil || !strings.Contains(err.Error(), "for Windows") {
		t.Fatalf("on another system: %v", err)
	}
	sshTrustWindows, sshTrustElevated = true, func() bool { return false }
	if err := run("--yes", "--account", "user_1"); err == nil || !strings.Contains(err.Error(), "elevated terminal") {
		t.Fatalf("not elevated: %v", err)
	}
	sshTrustElevated = func() bool { return true }
	for _, args := range [][]string{{"--yes"}, {"--yes", "--account", "user_2"}, {}} {
		if err := run(args...); err == nil {
			t.Fatalf("%v was accepted", args)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("refused runs sent %+v", sent)
	}
	if err := run("--yes", "--account", "user_1"); err != nil {
		t.Fatal(err)
	}
	var args adminapi.BindOwnerArgs
	if len(sent) != 1 || sent[0].Op != adminapi.OpBindOwner || json.Unmarshal(sent[0].Args, &args) != nil || args.AccountID != "user_1" {
		t.Fatalf("sent %+v", sent)
	}
}
