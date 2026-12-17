package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// Every surface (install summary, pairing, pb trust, pb status, pb doctor) says what is not set up, why, and the retry.
func TestBrowserTrustPendingMessageNamesTheDomainTheReasonAndTheRetry(t *testing.T) {
	for _, c := range []struct{ goos, domain, why, want string }{
		{"darwin", "example.test", trustNotApproved, "Browser HTTPS for *.example.test isn't set up: the certificate prompt wasn't approved, or macOS refused the certificate. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"darwin", "example.test", trustNoScreen, "Browser HTTPS for *.example.test isn't set up: macOS asks for approval on the Mac's screen and nobody is signed in there. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"windows", "example.test", trustNotTrusted, "Browser HTTPS for *.example.test isn't set up: the certificate isn't trusted yet. Everything else works. To enable it, run `pb trust`."},
		{"linux", "", trustNotTrusted, "Browser HTTPS isn't set up: the certificate isn't trusted yet. Everything else works. To enable it, run `pb trust`."},
	} {
		if got := browserTrustPendingMessage(c.goos, c.domain, c.why); got != c.want {
			t.Errorf("%s: got %q\nwant %q", c.goos, got, c.want)
		}
	}
}

// A fresh Mac install (2026.12.17.1) never showed the certificate prompt and then said "the certificate wasn't
// approved": the guard's start only checks trust, and install, pairing and sign-in only printed the warning. With a
// person at the terminal and someone signed in at the screen they now ask, as `pb trust` does; when they cannot,
// they say why, and never claim a prompt was declined.
func TestInstallAsksForBrowserTrustAtTheMac(t *testing.T) {
	restoreStatus, restoreMac, restoreScreen, restoreAsk := installedGuardStatus, trustPromptsAtScreen, macScreenUser, askBrowserTrust
	t.Cleanup(func() {
		installedGuardStatus, trustPromptsAtScreen, macScreenUser, askBrowserTrust = restoreStatus, restoreMac, restoreScreen, restoreAsk
	})
	trusted := false
	installedGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
		return machineguard.RuntimeStatus{Ready: true, TrustReady: trusted, DefaultBrowserDomain: "example.test"}, nil
	}
	trustPromptsAtScreen = true
	screen, asked, answer := true, 0, ""
	macScreenUser = func(context.Context) bool { return screen }
	askBrowserTrust = func(context.Context, io.Writer) string { asked++; return answer }

	if got := installedTrustWarnings(context.Background(), io.Discard, true); len(got) != 0 || asked != 1 {
		t.Fatalf("install at the Mac: warnings %q asked %d, want the prompt asked once and pb trust's own outcome", got, asked)
	}
	for _, c := range []struct {
		name         string
		ask, screen  bool
		answer, want string
		wantAsked    int
	}{
		{"pb status or --json never asks", false, true, "", trustNotTrusted, 0},
		{"nobody signed in at the screen", true, false, "", trustNoScreen, 0},
		{"no terminal for the administrator prompt", true, true, trustNoTerminal, trustNoTerminal, 1},
	} {
		asked, screen, answer = 0, c.screen, c.answer
		got := installedTrustWarnings(context.Background(), io.Discard, c.ask)
		if len(got) != 1 || !strings.Contains(got[0], ": "+c.want+".") || strings.Contains(got[0], "wasn't approved") || asked != c.wantAsked {
			t.Errorf("%s: warnings %q asked %d, want %q asked %d", c.name, got, asked, c.want, c.wantAsked)
		}
	}
	trusted, asked = true, 0
	if got := installedTrustWarnings(context.Background(), io.Discard, true); len(got) != 0 || asked != 0 {
		t.Fatalf("already trusted: warnings %q asked %d", got, asked)
	}
	trustPromptsAtScreen, trusted = false, false // Linux and Windows trust without a prompt at the guard's start
	if got := installedTrustWarnings(context.Background(), io.Discard, true); len(got) != 1 || asked != 0 {
		t.Fatalf("no prompt platform: warnings %q asked %d", got, asked)
	}
}

func TestTrustCommandIsIdempotentAndReportsPendingAsAWarning(t *testing.T) {
	restoreStatus, restoreAdmin, restoreMac, restoreScreen := installedGuardStatus, adminDo, trustPromptsAtScreen, macScreenUser
	t.Cleanup(func() {
		installedGuardStatus, adminDo, trustPromptsAtScreen, macScreenUser = restoreStatus, restoreAdmin, restoreMac, restoreScreen
	})
	trustPromptsAtScreen = false
	retries := 0
	var retryErr error
	adminDo = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		if request.Op != adminapi.OpTrust || len(request.Args) != 0 {
			t.Errorf("pb trust sent %+v", request)
		}
		retries++
		return adminapi.Response{}, retryErr
	}
	run := func(trusted bool) (string, string, error) {
		installedGuardStatus = func(context.Context) (machineguard.RuntimeStatus, error) {
			return machineguard.RuntimeStatus{Ready: true, TrustReady: trusted, DefaultBrowserDomain: "example.test"}, nil
		}
		command := trustCommand()
		var out, errOut bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&errOut)
		command.SetArgs(nil)
		err := command.Execute()
		return out.String(), errOut.String(), err
	}
	if out, _, err := run(true); err != nil || out != "Browser HTTPS is already set up.\n" || retries != 0 {
		t.Fatalf("already trusted: out %q err %v retries %d", out, err, retries)
	}
	if out, _, err := run(false); err != nil || out != "Browser HTTPS is set up.\n" || retries != 1 {
		t.Fatalf("approved: out %q err %v retries %d", out, err, retries)
	}
	retryErr = &adminclient.Refusal{Message: "waiting", Cause: &adminapi.Error{Code: adminapi.CodeTrustPending}}
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNotTrusted) || !strings.Contains(errOut, "pb trust") {
		t.Fatalf("pending: stderr %q err %v", errOut, err)
	}
	// On a Mac the prompt was shown, so pending means it was not approved; with nobody at the screen pb trust says
	// so and asks nothing.
	trustPromptsAtScreen = true
	macScreenUser = func(context.Context) bool { return true }
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNotApproved) {
		t.Fatalf("Mac not approved: stderr %q err %v", errOut, err)
	}
	macScreenUser = func(context.Context) bool { return false }
	before := retries
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: "+trustNoScreen) || retries != before {
		t.Fatalf("nobody at the screen: stderr %q err %v retries %d->%d", errOut, err, before, retries)
	}
}
