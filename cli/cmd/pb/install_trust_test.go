package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
)

// A certificate dialog that was cancelled, denied or left for its 2 minutes leaves install complete; every surface
// (install summary, pairing, pb status, pb doctor) says so in the same words.
func TestBrowserTrustPendingMessageNamesTheDomainAndTheRetry(t *testing.T) {
	for _, c := range []struct{ goos, domain, want string }{
		{"darwin", "example.test", "Browser HTTPS for *.example.test isn't set up: its certificate isn't trusted on this computer yet. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."},
		{"windows", "example.test", "Browser HTTPS for *.example.test isn't set up: its certificate isn't trusted on this computer yet. Everything else works. To enable it, run `pb trust`."},
		{"linux", "", "Browser HTTPS isn't set up: its certificate isn't trusted on this computer yet. Everything else works. To enable it, run `pb trust`."},
	} {
		if got := browserTrustPendingMessage(c.goos, c.domain); got != c.want {
			t.Errorf("%s: got %q\nwant %q", c.goos, got, c.want)
		}
	}
}

func TestTrustCommandIsIdempotentAndReportsPendingAsAWarning(t *testing.T) {
	restoreStatus, restoreAdmin := installedGuardStatus, adminDo
	t.Cleanup(func() { installedGuardStatus, adminDo = restoreStatus, restoreAdmin })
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
	if _, errOut, err := run(false); err != nil || !strings.Contains(errOut, "isn't set up: its certificate isn't trusted") || !strings.Contains(errOut, "pb trust") {
		t.Fatalf("not approved: stderr %q err %v", errOut, err)
	}
}
