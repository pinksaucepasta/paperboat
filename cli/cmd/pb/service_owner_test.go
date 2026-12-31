package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	sessionauth "github.com/pinksaucepasta/paperboat/cli/internal/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// fakeServiceOwner stands in for the Windows service: it records each bind-owner and answers with answer.
func fakeServiceOwner(t *testing.T, applies bool, answer error) *[]adminapi.BindOwnerArgs {
	t.Helper()
	sent := &[]adminapi.BindOwnerArgs{}
	previousApplies, previousCall, previousRegistered := serviceOwnerApplies, serviceOwnerCall, serviceRegisteredWith
	t.Cleanup(func() {
		serviceOwnerApplies, serviceOwnerCall, serviceRegisteredWith = previousApplies, previousCall, previousRegistered
	})
	serviceOwnerApplies = func() bool { return applies }
	serviceRegisteredWith = func(string) (string, error) { return "machine_abc", nil }
	serviceOwnerCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		var args adminapi.BindOwnerArgs
		if request.Op != adminapi.OpBindOwner || json.Unmarshal(request.Args, &args) != nil {
			t.Errorf("sent %+v", request)
		}
		*sent = append(*sent, args)
		return adminapi.Response{OK: answer == nil}, answer
	}
	return sent
}

// On Windows pb login ends by asking the service to pin the signed-in account for managed SSH, with the stored
// session's own token (the service checks it with the server); a plain pb login when already signed in asks again.
// Another OS user's sign-in is refused by the service and says so without failing the sign-in.
func TestLoginPinsTheSignedInAccountThroughTheService(t *testing.T) {
	f := &loginDeviceFixture{}
	srv := loginDeviceServer(t, f)
	ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "machine_abc", nil }
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment) error { return nil }
	})
	path, _ := browserLoginFixture(t, srv.URL)
	sent := fakeServiceOwner(t, true, nil)
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	want := adminapi.BindOwnerArgs{AccountID: "usr_browser", Email: "browser@example.test", AccessToken: "test-access", Issuer: srv.URL, MachineID: "machine_abc"}
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("pinned %+v, want %+v", *sent, want)
	}
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil || !strings.Contains(out, "Already signed in") {
		t.Fatalf("plain login again: %v %s", err, out)
	}
	if len(*sent) != 2 || (*sent)[1] != want {
		t.Fatalf("an already signed-in pb login pinned %+v", *sent)
	}

	for answer, says := range map[error]string{
		&adminapi.RoleError{Need: adminapi.RoleUser, LoginUser: "alice"}: "follows the sign-in of its Paperboat user (alice)",
		&adminapi.RoleError{Need: adminapi.RoleUser}:                     "its Paperboat user (the user it was installed for)",
		adminapi.ErrUnavailable:                                          "the Paperboat service is not running",
		errors.New("the server is unreachable"):                          "could not be set up for browser@example.test: the server is unreachable",
	} {
		sent := fakeServiceOwner(t, true, answer)
		out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser")
		if err != nil || len(*sent) != 1 || !strings.Contains(out, says) {
			t.Fatalf("answer %v: %v %s", answer, err, out)
		}
	}

	elsewhere := fakeServiceOwner(t, false, nil)
	if _, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil || len(*elsewhere) != 0 {
		t.Fatalf("without the Windows service: %v, pinned %+v", err, *elsewhere)
	}
}

// pb setup on a signed-out computer signs in through pb login, so it pins the account too.
func TestSetupPinsTheSignedInAccountThroughTheService(t *testing.T) {
	f := &loginDeviceFixture{}
	srv := loginDeviceServer(t, f)
	ctx := loginDeviceContext(t, srv, func(d *authDependencies) {
		d.localMachineID = func(*config.Config) (string, error) { return "machine_abc", nil }
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment) error { return nil }
	})
	ctx = withInstallDependencies(ctx, func(d *installDependencies) {
		d.setupBackend = func(*command.Context) (*api.Client, error) {
			return nil, &sessionauth.CredentialFailure{Cause: config.ErrNoCredentials}
		}
	})
	ctx = withHostDependencies(ctx, func(d *hostDependencies) { d.openBrowser = func(string) error { return nil } })
	path, _ := browserLoginFixture(t, srv.URL)
	sent := fakeServiceOwner(t, true, nil)
	out, _ := runBrowserLogin(t, ctx, path, "setup")
	if len(*sent) != 1 || (*sent)[0].AccountID != "usr_browser" || (*sent)[0].Issuer != srv.URL {
		t.Fatalf("setup pinned %+v\n%s", *sent, out)
	}
}

// A sign-in to another server than the one this computer is a machine on sends nothing to the service.
func TestLoginToAnotherServerPinsNothing(t *testing.T) {
	sent := fakeServiceOwner(t, true, nil)
	serviceRegisteredWith = func(issuer string) (string, error) {
		if issuer != "https://api.example.test" {
			return "", nil
		}
		return "machine_abc", nil
	}
	var out strings.Builder
	pinServiceOwner(t.Context(), &out, config.ProfileStore{}, "https://other.example.test", config.Account{ID: "usr_1", Email: "a@example.test"})
	if len(*sent) != 0 || out.Len() != 0 {
		t.Fatalf("another server: sent %+v, said %q", *sent, out.String())
	}
}
