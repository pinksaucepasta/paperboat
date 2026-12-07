package main

import "testing"

// Only a root run on macOS with a normal user behind sudo is handed to that user; every other run continues as it is.
func TestRootWithoutASudoUserInstallsAsRoot(t *testing.T) {
	for _, name := range []string{"SUDO_USER", "SUDO_UID", "SUDO_GID"} {
		t.Setenv(name, "")
	}
	for _, c := range []struct {
		platform string
		euid     int
	}{{"darwin", 0}, {"darwin", 501}, {"linux", 0}, {"linux", 1000}} {
		if err := macRootRunsAsSudoUser(c.platform, c.euid); err != nil {
			t.Fatalf("%s euid %d: got %v, want no refusal", c.platform, c.euid, err)
		}
	}
}
