package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/command"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// fakeServiceOwner stands in for the Windows service: it records each bind-owner and answers with answer.
func fakeServiceOwner(t *testing.T, applies bool, answer error) *[]adminapi.BindOwnerArgs {
	t.Helper()
	sent := &[]adminapi.BindOwnerArgs{}
	previousApplies, previousCall := serviceOwnerApplies, serviceOwnerCall
	t.Cleanup(func() { serviceOwnerApplies, serviceOwnerCall = previousApplies, previousCall })
	serviceOwnerApplies = func() bool { return applies }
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
		d.pairLoginDevice = func(*command.Context, string, *config.LoginEnrollment, string) error { return nil }
	})
	path, _ := browserLoginFixture(t, srv.URL)
	sent := fakeServiceOwner(t, true, nil)
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil {
		t.Fatalf("login: %v\n%s", err, out)
	}
	want := adminapi.BindOwnerArgs{AccountID: "usr_browser", Email: "browser@example.test", AccessToken: "test-access"}
	if len(*sent) != 1 || (*sent)[0] != want {
		t.Fatalf("pinned %+v, want %+v", *sent, want)
	}
	if out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil || !strings.Contains(out, "Already signed in") {
		t.Fatalf("plain login again: %v %s", err, out)
	}
	if len(*sent) != 2 || (*sent)[1] != want {
		t.Fatalf("an already signed-in pb login pinned %+v", *sent)
	}

	refused := fakeServiceOwner(t, true, &adminapi.RoleError{Need: adminapi.RoleUser, LoginUser: "alice"})
	out, err := runBrowserLogin(t, ctx, path, "login", "--no-browser")
	if err != nil || len(*refused) != 1 || !strings.Contains(out, "follows the sign-in of its Paperboat user (alice)") {
		t.Fatalf("another OS user's login: %v %s", err, out)
	}

	elsewhere := fakeServiceOwner(t, false, nil)
	if _, err := runBrowserLogin(t, ctx, path, "login", "--no-browser"); err != nil || len(*elsewhere) != 0 {
		t.Fatalf("without the Windows service: %v, pinned %+v", err, *elsewhere)
	}
}
