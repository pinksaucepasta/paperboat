//go:build windows

package hostinstall

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"golang.org/x/sys/windows"
)

// The machine root names one operator from the first install step, before the runtime record exists: no other
// account may be served by a SYSTEM parent.
func TestVerifyWindowsInstalledOwnerRefusesEveryOtherAccount(t *testing.T) {
	if !isAdministrator() {
		t.Fatal("requires an elevated Windows runner")
	}
	previous := windowsProgramDataRoot
	windowsProgramDataRoot = filepath.Join(t.TempDir(), "Paperboat")
	t.Cleanup(func() { windowsProgramDataRoot = previous })
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner, other := user.User.Sid.String(), "S-1-5-21-1-2-3-1002"
	if err := VerifyWindowsInstalledOwner(owner); err == nil {
		t.Fatal("a machine with no installation accepted an owner")
	}
	if err := ensureWindowsMachineDirectory(windowsProgramDataRoot, owner); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWindowsInstalledOwner(owner); err != nil {
		t.Fatalf("installed owner refused: %v", err)
	}
	if err := VerifyWindowsInstalledOwner(other); err == nil {
		t.Fatal("another account accepted")
	}
	if installed, err := windowsopenssh.InstalledOwnerSID(); err != nil || installed != "" {
		t.Fatalf("owner without a record = %q, %v", installed, err)
	}
	if catalog := WindowsSessionOwnerCatalogRoot(); catalog != filepath.Join(windowsProgramDataRoot, "session-owners") || strings.Contains(catalog, "users") {
		t.Fatalf("session owner catalog = %s", catalog)
	}
}

// With a runtime record for one account, every other account is refused: by the SYSTEM parents, by recovery, and by
// the installer step that would rewrite the machine root for it.
func TestRuntimeRecordRefusesEveryOtherAccount(t *testing.T) {
	if !isAdministrator() {
		t.Fatal("requires an elevated Windows runner")
	}
	previous := windowsProgramDataRoot
	windowsProgramDataRoot = filepath.Join(t.TempDir(), "Paperboat")
	t.Cleanup(func() { windowsProgramDataRoot = previous })
	token := windows.GetCurrentProcessToken()
	user, err := token.GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	owner, other := user.User.Sid.String(), "S-1-5-21-1-2-3-1002"
	source := installsource.Source{Version: "dev", Platform: "windows", Architecture: runtime.GOARCH, SHA256: strings.Repeat("0", 64), Length: 1, Distribution: installsource.Custom}
	config := WindowsRuntimeConfig{Schema: windowsConfigSchema, OwnerSID: owner, User: "tester", StateRoot: `C:\State`, Workspace: `C:\Users\tester`, ListenAddress: "127.0.0.1:8080", EnrollmentPending: true, TokenFile: WindowsHostdTokenPath(), Source: source, HostdSocket: testWindowsHostdSocket(t, source)}
	if err := writeWindowsConfigAt(config, windowsProgramDataRoot); err != nil {
		t.Fatal(err)
	}
	if installed, err := windowsopenssh.InstalledOwnerSID(); err != nil || installed != owner {
		t.Fatalf("recorded owner = %q, %v", installed, err)
	}
	if err := VerifyWindowsInstalledOwner(owner); err != nil {
		t.Fatalf("recorded owner refused: %v", err)
	}
	layout, err := service.DefaultLayout("windows")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := func(account string) []byte {
		captured := config
		captured.OwnerSID = account
		body, err := json.Marshal(windowsInstallationSnapshot{Config: &captured, Source: &source})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	if err := (windowsInstallationState{layout: layout, ownerSID: owner}).AuthorizeRecovery(context.Background(), snapshot(owner)); err != nil {
		t.Fatalf("recorded owner's recovery refused: %v", err)
	}
	if err := ensureWindowsMachineDirectory(windowsProgramDataRoot, other); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("machine root rewritten for another account: %v", err)
	}
	if err := VerifyWindowsInstalledOwner(owner); err != nil {
		t.Fatalf("refused rewrite changed the root: %v", err)
	}
	// Even a root that names the other account does not outrank the record.
	trusted, err := windowsRuntimeTrustedOwner()
	if err != nil {
		t.Fatal(err)
	}
	if err := applyWindowsOwnedDACL(windowsProgramDataRoot, trusted, windowsRuntimeCurrentRootDACL(other)); err != nil {
		t.Fatal(err)
	}
	if err := VerifyWindowsInstalledOwner(other); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("another account accepted against the record: %v", err)
	}
	foreign := windowsInstallationState{layout: layout, ownerSID: other}
	if err := foreign.AuthorizeRecovery(context.Background(), snapshot(other)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("another account authorized a recovery against the record: %v", err)
	}
	if err := foreign.AuthorizeRecovery(context.Background(), []byte(`{"installation_absent":true}`)); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("another account authorized removing the installation: %v", err)
	}
}
