package machineguard

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// golden 2026.12.17.1 G-47, CELL-pair, CELL-presence (linux): after sudo pb uninstall the login user's home kept
// ~/.config/paperboat/machineguard, empty folders the browser trust receipts lived in. The uninstall cleanup removes
// them once empty, and keeps ~/.config/paperboat when something else is in it.
func TestLinuxUserTrustCleanupLeavesNoEmptyPaperboatFolders(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("browser trust cleanup refuses root by design; this runs in the unprivileged test step")
	}
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	for _, keep := range []bool{false, true} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
		profile := filepath.Join(home, ".mozilla", "firefox", "profile.default")
		if err = os.MkdirAll(profile, 0o700); err != nil {
			t.Fatal(err)
		}
		fake := &fakeNSSDatabase{}
		databases := []linuxNSSDatabase{{Path: profile, Create: true}}
		if err = installLinuxUserTrustDatabases(t.Context(), home, uint32(os.Geteuid()), root, rootPEM, databases, fake.run); err != nil {
			t.Fatal(err)
		}
		paperboat := filepath.Join(home, ".config", "paperboat")
		if keep {
			if err = os.WriteFile(filepath.Join(paperboat, "config.toml"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err = cleanupLinuxUserTrust(t.Context(), fake.run); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Lstat(filepath.Join(paperboat, "machineguard")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("keep=%v: the machine guard folder survived the cleanup: %v", keep, err)
		}
		if _, err = os.Lstat(paperboat); errors.Is(err, os.ErrNotExist) == keep {
			t.Fatalf("keep=%v: ~/.config/paperboat after the cleanup: %v", keep, err)
		}
		if _, err = os.Stat(filepath.Join(home, ".config")); err != nil {
			t.Fatalf("~/.config went with the cleanup: %v", err)
		}
	}
}

// The leftover an older uninstall left (an empty ~/.config/paperboat/machineguard) never blocks a fresh install's
// browser trust.
func TestLinuxUserTrustInstallsOverAnEmptyLeftoverFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("browser trust cleanup refuses root by design; this runs in the unprivileged test step")
	}
	_, _, rootPEM := renewalFixture(t, 365)
	root, err := parseLocalTrustRoot(rootPEM)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	if err = os.MkdirAll(filepath.Join(home, ".config", "paperboat", "machineguard"), 0o755); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(home, ".mozilla", "firefox", "profile.default")
	if err = os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	fake := &fakeNSSDatabase{}
	databases := []linuxNSSDatabase{{Path: profile, Create: true}}
	if err = installLinuxUserTrustDatabases(t.Context(), home, uint32(os.Geteuid()), root, rootPEM, databases, fake.run); err != nil {
		t.Fatalf("browser trust over the leftover folder: %v", err)
	}
	if present, err := nssLocalRootPresent(t.Context(), profile, root, fake.run); err != nil || !present {
		t.Fatalf("root not installed over the leftover folder: present=%v err=%v", present, err)
	}
}
