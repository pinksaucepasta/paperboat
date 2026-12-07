//go:build windows

package hostruntimecmd

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
)

func TestSessionOwnerServiceRunsOnlyForTheInstalledOwner(t *testing.T) {
	// The record and machine-root refusals are hostinstall's (TestRuntimeRecordRefusesEveryOtherAccount).
	if reflect.ValueOf(verifySessionOwnerAccount).Pointer() != reflect.ValueOf(hostinstall.VerifyWindowsInstalledOwner).Pointer() {
		t.Fatal("the SYSTEM parent does not verify the installed owner")
	}
	previous := verifySessionOwnerAccount
	t.Cleanup(func() { verifySessionOwnerAccount = previous })
	const installed = "S-1-5-21-1-2-3-1001"
	refused := errors.New("not the installed owner")
	verifySessionOwnerAccount = func(sid string) error {
		if sid != installed {
			return refused
		}
		return nil
	}
	d := sessionowner.Descriptor{Instance: hostinstall.WindowsSessionOwnerInstance, Generation: strings.Repeat("a", 32), OwnerSID: "S-1-5-21-1-2-3-1002", Executable: `C:\pb.exe`}
	if _, err := sessionOwnerServiceEntry(d, `C:\catalog`); !errors.Is(err, refused) || !errors.Is(err, sessionowner.ErrInvalid) {
		t.Fatalf("another account error = %v", err)
	}
	d.OwnerSID = installed
	entry, err := sessionOwnerServiceEntry(d, `C:\catalog`)
	if err != nil {
		t.Fatal(err)
	}
	if entry.EnrolledSID != installed || entry.Name != "PaperboatSessionOwner-system-"+d.Generation || entry.LogPath != hostinstall.WindowsSessionOwnerLogPath() {
		t.Fatalf("service entry = %+v", entry)
	}
	d.Instance = "other"
	if _, err := sessionOwnerServiceEntry(d, `C:\catalog`); !errors.Is(err, sessionowner.ErrInvalid) {
		t.Fatalf("foreign instance error = %v", err)
	}
}
