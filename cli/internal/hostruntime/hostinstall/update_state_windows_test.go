//go:build windows && paperboat_native_e2e

package hostinstall

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/releaseeligibility"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

func TestSuppliedBundleStatePreservesReleaseEligibility(t *testing.T) {
	if !isAdministrator() {
		t.Fatal("requires an elevated Windows runner")
	}
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	request := Request{OwnerSID: user.User.Sid.String()}
	for _, existing := range []bool{false, true} {
		name := "new"
		if existing {
			name = "existing"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "updater")
			if existing {
				if err := ensureWindowsMachineDirectory(root, request.OwnerSID); err != nil {
					t.Fatal(err)
				}
			}
			store, err := releaseeligibility.NewFileStore(filepath.Join(root, "deferral.json"))
			if err != nil {
				t.Fatal(err)
			}
			for attempt := 0; attempt < 2; attempt++ {
				if err := secureUpdateState(root, request); err != nil {
					t.Fatal(err)
				}
				if _, present, err := store.CurrentDeferral(context.Background()); err != nil || present {
					t.Fatalf("supplied bundle state blocks release selection without a deferral: present=%v err=%v", present, err)
				}
			}
		})
	}
}

// The machine root grants the operator read access that its children inherit; the updater state and the
// service declarations are created with their own protected SYSTEM and Administrators DACLs instead.
func TestMachineStateKeepsUpdaterAndServicesFromTheOperator(t *testing.T) {
	if !isAdministrator() {
		t.Fatal("requires an elevated Windows runner")
	}
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureWindowsMachineState(user.User.Sid.String()); err != nil {
		t.Fatal(err)
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{layout.UpdateStateRoot, filepath.Join(WindowsProgramDataRoot(), "services")} {
		if !windowssecurity.ProtectedDACLMatches(directory, windowsPrivateStateDACL) {
			t.Fatalf("%s is readable beyond SYSTEM and Administrators", directory)
		}
	}
}
