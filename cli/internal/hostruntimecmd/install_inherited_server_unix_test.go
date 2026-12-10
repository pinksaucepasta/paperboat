//go:build darwin || linux

package hostruntimecmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// On Linux and macOS a fresh pb install could not tell "no server anywhere" and went on to the install lock
// and a sudo prompt; a computer with no saved configuration and no installed service has a definite none.
func TestInheritedInstallServerOnAFreshComputer(t *testing.T) {
	// The installed-service check refuses a group- or world-writable executable, and this test binary is the
	// executable: under umask 002 (the pool runners) it was rwxrwxr-x and the answer became "cannot tell".
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(executable, 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	// The machine's config is statedir's (root ignores PAPERBOAT_CONFIG: statedir.UserOverride), so the test gives
	// statedir its own base and runs the same as root or as a login user.
	t.Setenv(config.EnvConfigPath, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if server, known := InheritedInstallServer(); !known || server != "" {
		t.Fatalf("fresh computer: server %q known %t; want a definite none", server, known)
	}
	path, err := config.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"server_url":"https://api.example.test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if server, known := InheritedInstallServer(); !known || server != "https://api.example.test" {
		t.Fatalf("saved configuration: server %q known %t", server, known)
	}
}
