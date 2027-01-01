package hostruntimecmd

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// An uninstall goes on when the sessions processes could not be ended: the removal's own process sweep ends them.
func TestPaperboatdUninstallGoesOnWhenSessionsDoNotStop(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true, stopSessionsErr: errors.New("access denied")})
	if err := d.Uninstall(context.Background()); err != nil {
		t.Fatalf("uninstall: %v; want it to go on to the process sweep", err)
	}
}

func TestPaperboatdResetNamesWhatDidNotEnd(t *testing.T) {
	d := testPaperboatd(t, &fakePlatform{root: true, stopSessionsErr: errors.New("the terminals process 12 did not end")})
	err := d.Reset(context.Background())
	if !errors.Is(err, adminapi.ErrStateKept) {
		t.Fatalf("reset: %v; want state kept", err)
	}
	for _, want := range []string{"terminals process 12 did not end", "restart this computer", "pb reset"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("reset: %q does not say %q", err, want)
		}
	}
}

// set-user that changed the account says so, even when the old account's terminals could not be ended.
func TestPaperboatdSetUserSaysTheUserChangedWhenSessionsDoNotStop(t *testing.T) {
	d, platform := sshKeysTestPaperboatd(t)
	platform.stopSessionsErr = errors.New("access denied")
	name := otherLoginUserForTest(t)
	err := d.SetUser(t.Context(), adminapi.SetUserArgs{User: name})
	if err == nil {
		t.Fatal("set-user did not report the terminals that may still run")
	}
	for _, want := range []string{"login user was changed", "may still run", "access denied"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("set-user: %q does not say %q", err, want)
		}
	}
	if d.LoginUser() == "alice" {
		t.Fatal("the login user did not change")
	}
}
