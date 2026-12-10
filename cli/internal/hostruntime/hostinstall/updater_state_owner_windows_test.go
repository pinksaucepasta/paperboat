//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowstest"
	"golang.org/x/sys/windows"
)

// Clean Windows Sandbox, official build (was TestUpdaterStateIsOwnedByLocalSystemWhoeverCreatedIt): `pb update check`
// failed with "release deferral is unavailable: release eligibility directory could not be inspected". The elevated
// installer creates root\update (owner Administrators) before the service first runs, and the deferral store accepted
// only a LocalSystem-owned directory. The installer's layout must be one the store reads; a root\update another
// account owns is still refused.
func TestUpdaterStateWorksWhoeverCreatedIt(t *testing.T) {
	if allowed, err := checkAdministrator(); err != nil {
		t.Fatal(err)
	} else if !allowed {
		t.Skip("elevated Windows runner required")
	}
	windowstest.OwnNewObjectsAsAdministrators(t) // as the elevated installer's folders are
	scratch := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(scratch, "base"), filepath.Join(scratch, "run")))
	if err := PrepareWindowsStateDirs(statedir.Install{SID: testSID}); err != nil {
		t.Fatal(err)
	}
	store, err := releaseeligibility.NewFileStore(filepath.Join(statedir.UpdateDir(), "deferral.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, present, err := store.CurrentDeferral(context.Background()); err != nil || present {
		t.Fatalf("the deferral store refused the installer's root\\update: present=%v err=%v", present, err)
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if statedir.TrustedWindowsOwner(user.User.Sid) {
		return // a runner that is itself LocalSystem has no other account to hand the folder to
	}
	if err := windows.SetNamedSecurityInfo(statedir.UpdateDir(), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, user.User.Sid, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CurrentDeferral(context.Background()); !errors.Is(err, releaseeligibility.ErrUnsafePath) {
		t.Fatalf("a root\\update owned by %s was accepted: %v", user.User.Sid, err)
	}
}
