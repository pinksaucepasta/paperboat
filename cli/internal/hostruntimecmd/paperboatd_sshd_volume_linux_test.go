package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// sshd asks pb for the keys only for a home the container runtime made writable by others, and always stays strict.
func TestUserSSHDAsksPbForTheKeysOfAVolumeHome(t *testing.T) {
	old := containerVolume
	t.Cleanup(func() { containerVolume = old })
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "ssh_host_ed25519_key"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, volume := range []bool{false, true} {
		containerVolume = func(string) bool { return volume }
		path, err := prepareUserSSHD(t.Context(), sshdTarget{keyDir: directory, port: 2222})
		if err != nil {
			t.Fatal(err)
		}
		config, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if asks := strings.Contains(string(config), "\nAuthorizedKeysFile none\nAuthorizedKeysCommand /"); asks != volume || strings.Contains(string(config), "StrictModes") {
			t.Errorf("home on a container volume %v:\n%s", volume, config)
		}
	}
}
