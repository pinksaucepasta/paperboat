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
	if err := prepareWindowsPairEnvironment(t.Context(), stateRoot, "https://control.example.test"); err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	if !windowssecurity.OwnerMatchesSID(written, user.User.Sid) {
		t.Fatal("the pair's ENV setup wrote a file the login user does not own")
	}
}
