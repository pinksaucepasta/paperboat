//go:build windows

package rootupdate

import (
	"os/user"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// testRoot points statedir at a fresh directory laid out by statedir.Ensure (root\ is SYSTEM + Administrators only,
// as paperboatd's is), so every root file passes the real trusted checks. That needs an elevated process: the tests
// that call it are in cli/tools/win-test-exec/elevated_tests.txt.
func testRoot(t *testing.T) {
	t.Helper()
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("needs an elevated process: root\\ is SYSTEM + Administrators only")
	}
	ownNewObjectsAsAdministrators(t)
	dir := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(dir, "state"), filepath.Join(dir, "run")))
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := statedir.Ensure(statedir.Install{LoginUser: account.Username, UID: -1, GID: -1, SID: account.Uid}); err != nil {
		t.Fatal(err)
	}
}

// ownNewObjectsAsAdministrators makes BUILTIN\Administrators this process's default owner until the test ends.
// paperboatd creates its files as SYSTEM and a UAC-elevated administrator as Administrators, but an elevated CI
// account (runneradmin) keeps itself as default owner, which root\'s checks rightly refuse.
func ownNewObjectsAsAdministrators(t *testing.T) {
	t.Helper()
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY|windows.TOKEN_ADJUST_DEFAULT, &token); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { token.Close() })
	var length uint32
	_ = windows.GetTokenInformation(token, windows.TokenOwner, nil, 0, &length)
	if length < uint32(unsafe.Sizeof(tokenOwner{})) {
		t.Fatal("the process token's owner could not be read")
	}
	previous := make([]byte, length)
	if err := windows.GetTokenInformation(token, windows.TokenOwner, &previous[0], length, &length); err != nil {
		t.Fatal(err)
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(owner *tokenOwner) error {
		return windows.SetTokenInformation(token, windows.TokenOwner, (*byte)(unsafe.Pointer(owner)), uint32(unsafe.Sizeof(*owner)))
	}
	if err := apply(&tokenOwner{Owner: administrators}); err != nil {
		t.Fatalf("make Administrators the default owner: %v", err)
	}
	t.Cleanup(func() {
		if err := apply((*tokenOwner)(unsafe.Pointer(&previous[0]))); err != nil {
			t.Errorf("restore the default owner: %v", err)
		}
	})
}

// tokenOwner is TOKEN_OWNER.
type tokenOwner struct{ Owner *windows.SID }
