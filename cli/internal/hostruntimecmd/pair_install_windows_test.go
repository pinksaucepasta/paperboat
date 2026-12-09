//go:build windows

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// The elevated pb pair shows the account the token enrols into (email and id) in its own console and installs only
// after an administrator confirmed it, or --yes named exactly that id; the confirmed account goes to paperboatd with
// the token (root\enrollment.json), which checks it against its own fetch. A swapped token shows, and is refused as,
// the other account.
func TestWindowsPairInstallsOnlyTheAccountTheAdministratorConfirmed(t *testing.T) {
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	elevated, install, load, owner := windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner
	t.Cleanup(func() {
		windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner = elevated, install, load, owner
	})
	var steps []string
	ownerErr := error(nil)
	windowsProcessElevated = func() bool { return true }
	windowsPairingOwner = func(_ context.Context, _, token string) (wire.PairingOwnerClaims, error) {
		steps = append(steps, "owner "+token)
		return wire.PairingOwnerClaims{AccountID: "user_1", Email: "ana@example.test"}, ownerErr
	}
	windowsInstallService = func(_ context.Context, request hostinstall.InstallRequest) error {
		steps = append(steps, "install "+request.EnrollmentCredential+" "+request.OwnerAccountID+" "+request.OwnerEmail)
		return nil
	}
	windowsLoadIdentity = func(string, time.Time) (enrollment.RuntimeIdentity, error) {
		steps = append(steps, "enrolled")
		return enrollment.RuntimeIdentity{MachineID: "m1"}, nil
	}
	pair := func(confirm OwnerConfirmation) (string, error) {
		steps = nil
		var console bytes.Buffer
		confirm.Command, confirm.Out = "pb pair", &console
		request := windowsPairRequest{ServerURL: "https://127.0.0.1:1", Token: "pbe_token", Confirm: confirm}
		err := runWindowsPairInstall(t.Context(), request, io.Discard, io.Discard)
		return console.String(), err
	}
	for name, confirm := range map[string]OwnerConfirmation{
		"declined":                     {Terminal: true, In: strings.NewReader("n\n")},
		"no answer":                    {Terminal: true, In: strings.NewReader("")},
		"no console and no --yes":      {},
		"--yes without --account":      {Yes: true},
		"swapped token: other account": {Yes: true, Account: "user_2"},
	} {
		if _, err := pair(confirm); err == nil || strings.Join(steps, ", ") != "owner pbe_token" {
			t.Fatalf("%s: %v, ran %q", name, err, steps)
		}
	}
	console, _ := pair(OwnerConfirmation{Terminal: true, In: strings.NewReader("y\n")}) // the ENV step may stay pending
	if !strings.Contains(console, "Managed SSH will trust ana@example.test (account user_1) on this machine. Continue? [y/N]") {
		t.Fatalf("console showed %q", console)
	}
	if got := strings.Join(steps, ", "); got != "owner pbe_token, install pbe_token user_1 ana@example.test, enrolled" {
		t.Fatalf("pair ran %q", got)
	}
	if _, _ = pair(OwnerConfirmation{Yes: true, Account: "user_1"}); strings.Join(steps, ", ") != "owner pbe_token, install pbe_token user_1 ana@example.test, enrolled" {
		t.Fatalf("--yes --account user_1 ran %q", steps)
	}
	ownerErr = errors.New("the statement is for another install command")
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || strings.Join(steps, ", ") != "owner pbe_token" {
		t.Fatalf("an unverified owner: %v, ran %q", err, steps)
	}
}
