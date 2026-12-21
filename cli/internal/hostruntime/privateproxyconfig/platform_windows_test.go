//go:build windows

package privateproxyconfig

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// The real registry of the account that runs the tests: install, what Windows then hands to browsers, and the undo of a
// new process after a crash. The account's own value is put back whatever happens. In CI only: it changes the setting.
func TestWindowsRealRegistryInstallAndCrashRecovery(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") != "true" {
		t.Skip("changes this account's proxy setting: runs on CI machines only")
	}
	real := currentUserRegistry{}
	if ok, err := real.PersonalUser(t.Context()); err != nil || !ok {
		t.Fatalf("this account is refused: %v %v", ok, err)
	}
	before, err := real.GetAutoConfigURL(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = real.SetAutoConfigURL(context.Background(), before) })
	if err := real.SetAutoConfigURL(t.Context(), RegistryValue{}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "journal.json")
	manager, _ := New(path, NewWindowsAdapter(real))
	if err := manager.Install(t.Context(), ownPAC); err != nil {
		t.Fatalf("install: %v (%v)", err, errors.Unwrap(err))
	}
	if browser, err := BrowserProxy(t.Context()); err != nil || browser != BrowserPaperboat {
		t.Fatalf("browser setting %q %v", browser, err)
	}
	if got := internetExplorerPAC(t); got != ownPAC {
		t.Fatalf("Windows gives browsers the PAC %q", got)
	}
	crashed, _ := New(path, NewWindowsAdapter(real)) // no Remove ran
	if err := crashed.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if value, err := real.GetAutoConfigURL(t.Context()); err != nil || value.Exists {
		t.Fatalf("the setting stayed: %+v %v", value, err)
	}
	if got := internetExplorerPAC(t); got != "" {
		t.Fatalf("Windows still gives browsers the PAC %q", got)
	}
	if err := real.SetAutoConfigURL(t.Context(), RegistryValue{Exists: true, Kind: registry.SZ, Data: []byte("http://wpad.example.test/p.pac")}); err != nil {
		t.Fatal(err)
	}
	if err := crashed.Install(t.Context(), ownPAC); !errors.Is(err, ErrOtherProxy) {
		t.Fatalf("a company PAC was replaced: %v", err)
	}
	if browser, err := BrowserProxy(t.Context()); err != nil || browser != BrowserOther {
		t.Fatalf("browser setting %q %v", browser, err)
	}
}

// internetExplorerPAC is WinHttpGetIEProxyConfigForCurrentUser's PAC URL: what Chrome and Edge read.
func internetExplorerPAC(t *testing.T) string {
	t.Helper()
	var config struct {
		autoDetect                   int32
		autoConfigURL, proxy, bypass *uint16
	}
	call := windows.NewLazySystemDLL("winhttp.dll").NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	if ok, _, err := call.Call(uintptr(unsafe.Pointer(&config))); ok == 0 {
		t.Fatalf("read the Internet Settings: %v", err)
	}
	return windows.UTF16PtrToString(config.autoConfigURL)
}

func TestWindowsManagerRejectsUnprotectedJournalAndRecovers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.json")
	adapter := &fakeAdapter{state: "prior"}
	manager, _ := New(path, adapter)
	if err := manager.Install(t.Context(), "http://127.0.0.1:99/private.pac"); err != nil {
		t.Fatal(err)
	}
	original, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal("fixture ACL read failed")
	}
	originalDACL, _, err := original.DACL()
	if err != nil {
		t.Fatal("fixture DACL read failed")
	}
	permissive, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;WD)")
	if err != nil {
		t.Fatal("fixture descriptor failed")
	}
	dacl, _, err := permissive.DACL()
	if err != nil {
		t.Fatal("fixture descriptor DACL failed")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal("fixture ACL change failed")
	}
	if err := manager.Recover(t.Context()); err == nil {
		t.Fatal("untrusted journal accepted")
	}
	if adapter.state != "http://127.0.0.1:99/private.pac" {
		t.Fatal("untrusted journal mutated platform")
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, originalDACL, nil); err != nil {
		t.Fatal("fixture ACL restoration failed")
	}
	if err := manager.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if adapter.state != "prior" {
		t.Fatal("protected journal recovery lost prior state")
	}
}
