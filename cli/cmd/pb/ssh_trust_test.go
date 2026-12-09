package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// pb ssh trust runs only elevated on Windows, signs in afresh against root's control URL (the user's config, saved
// session and environment choose nothing), and sends bind-owner only after a person confirmed that sign-in's email and
// id (or --yes named its exact id). bind-owner carries the sign-in's own token for paperboatd to check.
func TestSSHTrustBindsOnlyTheConfirmedFreshSignInFromAnElevatedTerminal(t *testing.T) {
	windows, elevated, install, signIn, do := sshTrustWindows, sshTrustElevated, sshTrustInstall, sshTrustSignIn, adminDo
	parent, console := sshTrustParent, sshTrustConsole
	t.Cleanup(func() {
		sshTrustWindows, sshTrustElevated, sshTrustInstall, sshTrustSignIn, adminDo = windows, elevated, install, signIn, do
		sshTrustParent, sshTrustConsole = parent, console
	})
	sshTrustParent = func() bool { return true }
	sshTrustConsole = func(io.Reader, io.Writer) bool { return false }
	// What the login user controls points elsewhere: none of it is read.
	t.Setenv(config.EnvConfigPath, t.TempDir()+"/attacker-config.json")
	t.Setenv("PAPERBOAT_CONTROL_CA_FILE", t.TempDir()+"/attacker-ca.pem")
	var sent []adminapi.Request
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		sent = append(sent, request)
		return adminapi.Response{OK: true}, nil
	}
	sshTrustInstall = func() (statedir.Install, error) {
		return statedir.Install{ControlURL: "https://root.example.test"}, nil
	}
	var signIns, ended []string
	sshTrustSignIn = func(_ context.Context, controlURL string, _ io.Writer) (trustSession, error) {
		signIns = append(signIns, controlURL)
		return trustSession{Me: api.Me{ID: "user_1", Email: "ada@example.test"}, AccessToken: "at_fresh", end: func() { ended = append(ended, "at_fresh") }}, nil
	}
	answer := "y\n"
	run := func(args ...string) (string, error) {
		command := sshTrustCommand()
		command.SetArgs(args)
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&bytes.Buffer{})
		command.SetIn(strings.NewReader(answer)) // counts only where sshTrustConsole says a person answers
		err := command.ExecuteContext(t.Context())
		return out.String(), err
	}
	sshTrustWindows, sshTrustElevated = false, func() bool { return true }
	if _, err := run("--yes", "--account", "user_1"); err == nil || !strings.Contains(err.Error(), "for Windows") {
		t.Fatalf("on another system: %v", err)
	}
	sshTrustWindows, sshTrustElevated = true, func() bool { return false }
	if _, err := run("--yes", "--account", "user_1"); err == nil || !strings.Contains(err.Error(), "elevated terminal") {
		t.Fatalf("not elevated: %v", err)
	}
	if len(signIns) != 0 {
		t.Fatalf("signed in before the checks: %q", signIns)
	}
	sshTrustElevated = func() bool { return true }
	for _, args := range [][]string{{"--yes"}, {"--yes", "--account", "user_2"}, {}} {
		if _, err := run(args...); err == nil {
			t.Fatalf("%v was accepted", args)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("refused runs sent %+v", sent)
	}
	out, err := run("--yes", "--account", "user_1")
	if err != nil || !strings.Contains(out, "ada@example.test (account user_1)") {
		t.Fatalf("%q %v", out, err)
	}
	var args adminapi.BindOwnerArgs
	if len(sent) != 1 || sent[0].Op != adminapi.OpBindOwner || json.Unmarshal(sent[0].Args, &args) != nil ||
		args != (adminapi.BindOwnerArgs{AccountID: "user_1", Email: "ada@example.test", AccessToken: "at_fresh"}) {
		t.Fatalf("sent %+v", sent)
	}
	// H1: started through UAC by a standard process, --yes is ignored and nothing is sent without a console.
	sent, sshTrustParent = nil, func() bool { return false }
	if _, err := run("--yes", "--account", "user_1"); err == nil || len(sent) != 0 {
		t.Fatalf("--yes from a standard parent: %v, sent %+v", err, sent)
	}
	// The console question: n binds nothing, y binds the shown account.
	sshTrustConsole, answer = func(io.Reader, io.Writer) bool { return true }, "n\n"
	if _, err := run(); err == nil || len(sent) != 0 {
		t.Fatalf("answered n: %v, sent %+v", err, sent)
	}
	answer = "y\n"
	if _, err := run(); err != nil || len(sent) != 1 || sent[0].Op != adminapi.OpBindOwner {
		t.Fatalf("answered y: %v, sent %+v", err, sent)
	}
	for _, url := range signIns {
		if url != "https://root.example.test" {
			t.Fatalf("signed in at %q", url)
		}
	}
	if len(ended) != len(signIns) {
		t.Fatalf("%d sign-ins, %d revoked", len(signIns), len(ended))
	}
}
