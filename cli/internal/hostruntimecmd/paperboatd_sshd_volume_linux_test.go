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
	if self, err := os.Executable(); err != nil || os.Chmod(self, 0o755) != nil { // whatever the umask go built it with
		t.Fatal("test binary", err)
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
		if asks := strings.Contains(string(config), "\nAuthorizedKeysFile none\nAuthorizedKeysCommand /usr/bin/env /"); asks != volume || strings.Contains(string(config), "StrictModes") {
			t.Errorf("home on a container volume %v:\n%s", volume, config)
		}
	}
}

// pb in the user's own directory may answer sshd; one that others can write may not.
func TestOnlyAPbNobodyElseCanChangeAnswersSSHD(t *testing.T) {
	directory := t.TempDir()
	pb := filepath.Join(directory, "pb")
	if err := os.WriteFile(pb, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := onlyOwnExecutable(pb); err != nil {
		t.Fatalf("the user's own pb: %v", err)
	}
	for _, open := range []struct {
		path string
		mode os.FileMode
	}{{pb, 0o777}, {directory, 0o777}} {
		before, _ := os.Stat(open.path)
		if err := os.Chmod(open.path, open.mode); err != nil {
			t.Fatal(err)
		}
		if err := onlyOwnExecutable(pb); err == nil {
			t.Errorf("accepted with %s writable by everyone", open.path)
		}
		if err := os.Chmod(open.path, before.Mode()); err != nil {
			t.Fatal(err)
		}
	}
}
