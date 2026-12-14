//go:build windows

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// The elevated pb pair wrote the machine's ENV custody under user\runtime with an administrator token, so those files
// were owned by Administrators and the login user's host child refused them. The ENV setup runs unelevated: what it
// writes belongs to the user.
func TestWindowsPairEnvironmentWritesAsTheUnelevatedUser(t *testing.T) {
	if !windows.GetCurrentProcessToken().IsElevated() {
		t.Skip("elevated Windows runner required")
	}
	previous := pairEnvironment
	t.Cleanup(func() { pairEnvironment = previous })
	stateRoot := t.TempDir()
	written := filepath.Join(stateRoot, "custody.json")
	pairEnvironment = func(_ context.Context, root, _ string) error {
		return os.WriteFile(filepath.Join(root, "custody.json"), []byte("{}"), 0o600)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareWindowsPairEnvironment(t.Context(), stateRoot, "https://control.example.test", user.User.Sid.String()); err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.OwnerMatchesSID(written, user.User.Sid) {
		t.Fatal("the pair's ENV setup wrote a file the login user does not own")
	}
}

// An elevating account other than the login user must never write the login user's ENV custody: its files would carry
// that account's SID, which the login user's host child refuses. Nothing runs; the host child sets ENV up itself.
func TestWindowsPairEnvironmentRefusesAnAccountOtherThanTheLoginUser(t *testing.T) {
	previous, previousSID := pairEnvironment, pairAccountSID
	t.Cleanup(func() { pairEnvironment, pairAccountSID = previous, previousSID })
	ran := false
	pairEnvironment = func(context.Context, string, string) error { ran = true; return nil }
	pairAccountSID = func() (string, error) { return "S-1-5-21-1-2-3-500", nil } // the administrator who elevated
	err := prepareWindowsPairEnvironment(t.Context(), t.TempDir(), "https://control.example.test", "S-1-5-21-1-2-3-1001")
	if err == nil || ran {
		t.Fatalf("another account ran the login user's ENV setup: ran=%v err=%v", ran, err)
	}
}
