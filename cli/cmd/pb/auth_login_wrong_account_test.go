package main

import (
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// a test Mac 2026-11-05: pb login --reauth approved by a different account ended with only "Paperboat could not
// finish the command". The refusal is right; the message must name both accounts and the way out.
func TestReauthApprovedByAnotherAccountNamesBothAccounts(t *testing.T) {
	f := &loginDeviceFixture{}
	srv := loginDeviceServer(t, f)
	ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "machine_abc", nil }
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment, string) error { return nil }
	})
	path, _ := browserLoginFixture(t, srv.URL)
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	f.approvedBy = "other@example.test"
	_, err := runBrowserLogin(t, ctx, path, "login", "--reauth", "--no-browser")
	if err == nil {
		t.Fatal("reauth approved by another account succeeded")
	}
	shown := commandFailureMessage(err, classifyCommandFailure(err))
	for _, want := range []string{"browser@example.test", "other@example.test", "pb login --change-account"} {
		if !strings.Contains(shown, want) {
			t.Fatalf("shown message lacks %q: %q", want, shown)
		}
	}
}

// Without --reauth an approval by another account is adopted, as `tailscale login` does (user decision 12-07): one
// line says it switched and the sign-in finishes.
func TestLoginApprovedByAnotherAccountSwitchesToIt(t *testing.T) {
	f := &loginDeviceFixture{}
	srv := loginDeviceServer(t, f)
	ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "", nil } // signed in, not added: same account expected
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment, string) error { return nil }
	})
	path, store := browserLoginFixture(t, srv.URL)
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	f.approvedBy, f.session = "other@example.test", "cls_other"
	out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser")
	if err != nil || !strings.Contains(out, "Approved by other@example.test; switching this computer from browser@example.test.") {
		t.Fatalf("login: %v\n%s", err, out)
	}
	if profile, err := store.Load(srv.URL); err != nil || profile.Account.ID != "usr_other" {
		t.Fatalf("approver's account not adopted: %v %+v", err, profile)
	}
}
