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

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/enrollment"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// The elevated pb pair shows the account the token enrols into (email and id) in its own console and installs only
// after an administrator confirmed it, or --yes named exactly that id; the confirmed account goes to paperboatd with
// the token (root\enrollment.json), which checks it against its own fetch. A swapped token shows, and is refused as,
// the other account.
func TestWindowsPairInstallsOnlyTheAccountTheAdministratorConfirmed(t *testing.T) {
	t.Setenv(localtestroot.EnvName, t.TempDir())
	elevated, install, load, owner := windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner
	parent, readInstall, server := windowsParentElevated, windowsReadInstall, buildinfo.DefaultServerURL
	t.Cleanup(func() {
		windowsProcessElevated, windowsInstallService, windowsLoadIdentity, windowsPairingOwner = elevated, install, load, owner
		windowsParentElevated, windowsReadInstall, buildinfo.DefaultServerURL = parent, readInstall, server
	})
	buildinfo.DefaultServerURL = "https://127.0.0.1:1"
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	parentElevated := true
	windowsParentElevated = func() bool { return parentElevated }
	var steps []string
	ownerErr := error(nil)
	windowsProcessElevated = func() bool { return true }
	windowsPairingOwner = func(_ context.Context, _, token string) (wire.PairingOwnerClaims, error) {
		steps = append(steps, "owner "+token)
		return wire.PairingOwnerClaims{AccountID: "user_1", Email: "ana@example.test"}, ownerErr
	}
	// D14: the elevated install pins exactly this pb's verified bytes.
	_, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	windowsInstallService = func(_ context.Context, request hostinstall.InstallRequest) error {
		if request.SourceLength != source.Length || request.SourceSHA256 != source.SHA256 {
			t.Errorf("install request digest %d %q, want this pb's %d %q", request.SourceLength, request.SourceSHA256, source.Length, source.SHA256)
		}
		steps = append(steps, "install "+request.EnrollmentCredential+" "+request.OwnerAccountID+" "+request.OwnerEmail)
		if request.MachineName != "build-box" {
			t.Errorf("pb pair --name build-box installed with machine name %q", request.MachineName)
		}
		writeServerHeartbeat(t, statedir.RuntimeDir(), 1) // the new host's first hostd goes online at once
		return nil
	}
	windowsLoadIdentity = func(string, time.Time) (enrollment.RuntimeIdentity, error) {
		steps = append(steps, "enrolled")
		return enrollment.RuntimeIdentity{MachineID: "m1"}, nil
	}
	serverURL := "https://127.0.0.1:1"
	pair := func(confirm OwnerConfirmation) (string, error) {
		steps = nil
		var console bytes.Buffer
		confirm.Command, confirm.Out = "pb pair", &console
		request := windowsPairRequest{ServerURL: serverURL, Token: "pbe_token", Name: "build-box", Confirm: confirm}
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
	if !strings.Contains(console, "Managed SSH will trust ana@example.test (account user_1 on 127.0.0.1:1) on this machine. Continue? [y/N]") {
		t.Fatalf("console showed %q", console)
	}
	if got := strings.Join(steps, ", "); got != "owner pbe_token, install pbe_token user_1 ana@example.test, enrolled" {
		t.Fatalf("pair ran %q", got)
	}
	if _, _ = pair(OwnerConfirmation{Yes: true, Account: "user_1"}); strings.Join(steps, ", ") != "owner pbe_token, install pbe_token user_1 ana@example.test, enrolled" {
		t.Fatalf("--yes --account user_1 ran %q", steps)
	}
	// H1: started through UAC by a standard process (standard parent), --yes --account is ignored: without a console
	// nothing is installed; a standard pb with --yes refuses before asking UAC at all.
	parentElevated = false
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || strings.Join(steps, ", ") != "owner pbe_token" {
		t.Fatalf("--yes from a standard parent: %v, ran %q", err, steps)
	}
	windowsProcessElevated = func() bool { return false }
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || !strings.Contains(err.Error(), "elevated terminal") || len(steps) != 0 {
		t.Fatalf("--yes from a standard pb: %v, ran %q", err, steps)
	}
	windowsProcessElevated, parentElevated = func() bool { return true }, true
	// H2: only this build's server or the installed one; another is refused before anything is asked or written.
	serverURL = "https://evil.example.test"
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || !strings.Contains(err.Error(), "refuses the server") || len(steps) != 0 {
		t.Fatalf("a foreign server: %v, ran %q", err, steps)
	}
	sid, err := currentBootstrapSID()
	if err != nil {
		t.Fatal(err)
	}
	windowsReadInstall = func() (statedir.Install, error) {
		return statedir.Install{ControlURL: "https://evil.example.test/", SID: sid}, nil
	}
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); len(steps) == 0 {
		t.Fatalf("the server root's install record names was refused: %v", err)
	}
	serverURL = "https://127.0.0.1:1"
	ownerErr = errors.New("the statement is for another install command")
	if _, err := pair(OwnerConfirmation{Yes: true, Account: "user_1"}); err == nil || strings.Join(steps, ", ") != "owner pbe_token" {
		t.Fatalf("an unverified owner: %v, ran %q", err, steps)
	}
}
