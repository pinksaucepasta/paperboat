//go:build windows

package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// pb pair learns the token's account from the server before the token reaches the service (and so the login user's
// host child), and binds that account once the machine enrolled. No verified owner: nothing is installed.
func TestWindowsPairBindsTheServerNamedOwner(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	elevated, install, load, owner, call := windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner, windowsAdminCall
	t.Cleanup(func() {
		windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner, windowsAdminCall = elevated, install, load, owner, call
	})
	var steps []string
	ownerErr := error(nil)
	windowsProcessElevated = func() bool { return true }
	windowsPairingOwner = func(_ context.Context, _, token string) (wire.PairingOwnerClaims, error) {
		steps = append(steps, "owner "+token)
		return wire.PairingOwnerClaims{AccountID: "user_1"}, ownerErr
	}
	windowsInstallService = func(_ context.Context, request hostinstall.InstallRequest) error {
		steps = append(steps, "install "+request.EnrollmentCredential)
		return nil
	}
	windowsLoadIdentity = func(string, time.Time) (enrollment.RuntimeIdentity, error) {
		steps = append(steps, "enrolled")
		return enrollment.RuntimeIdentity{MachineID: "m1"}, nil
	}
	windowsAdminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		var args adminapi.BindOwnerArgs
		_ = json.Unmarshal(request.Args, &args)
		steps = append(steps, string(request.Op)+" "+args.AccountID)
		return adminapi.Response{OK: true}, nil
	}
	request := windowsPairRequest{ServerURL: "https://127.0.0.1:1", Token: "pbe_token"}
	_ = runWindowsPairInstall(t.Context(), request, io.Discard, io.Discard) // the ENV step may stay pending here
	if got := strings.Join(steps, ", "); got != "owner pbe_token, install pbe_token, enrolled, bind-owner user_1" {
		t.Fatalf("pair ran %q", got)
	}
	steps, ownerErr = nil, errors.New("the statement is for another install command")
	if err := runWindowsPairInstall(t.Context(), request, io.Discard, io.Discard); err == nil || strings.Join(steps, ", ") != "owner pbe_token" {
		t.Fatalf("an unverified owner: %v, ran %q", err, steps)
	}
}
