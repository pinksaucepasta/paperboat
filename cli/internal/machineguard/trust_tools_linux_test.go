//go:build linux

package machineguard

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeTrustToolHost puts a fake apt-get first on PATH (it logs its arguments and creates certutil, as the package
// would) and an os-release file naming id, with root as the effective user.
func fakeTrustToolHost(t *testing.T, id string) (installLog string, bin string) {
	t.Helper()
	bin = t.TempDir()
	installLog = filepath.Join(bin, "apt.log")
	script := "#!/bin/sh\necho \"$@\" > " + installLog + "\nprintf '#!/bin/sh\\n' > " + filepath.Join(bin, "certutil") + "\nchmod +x " + filepath.Join(bin, "certutil") + "\n"
	if err := os.WriteFile(filepath.Join(bin, "apt-get"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The fake apt-get needs chmod, and nothing else of the host's PATH (a real certutil there would hide the install).
	chmod, err := exec.LookPath("chmod")
	if err != nil {
		t.Skip("no chmod:", err)
	}
	tools := t.TempDir()
	if err := os.Symlink(chmod, filepath.Join(tools, "chmod")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+tools)
	release := filepath.Join(t.TempDir(), "os-release")
	if err := os.WriteFile(release, []byte("NAME=\"Test\"\nID="+id+"\nID_LIKE=\"debian\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	previousRelease, previousEuid := osReleasePath, trustToolsEuid
	osReleasePath, trustToolsEuid = release, func() int { return 0 }
	t.Cleanup(func() { osReleasePath, trustToolsEuid = previousRelease, previousEuid })
	return installLog, bin
}

// Without certutil the root guard installs the distribution's NSS package (the old install did the same).
func TestEnsureLocalTrustToolsInstallsCertutilThroughThePackageManager(t *testing.T) {
	log, _ := fakeTrustToolHost(t, "ubuntu")
	if err := ensureLocalTrustTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(log)
	if err != nil || !strings.Contains(string(got), "install -y --no-upgrade --no-install-recommends libnss3-tools") {
		t.Fatalf("apt-get ran %q (%v)", got, err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := ensureLocalTrustTools(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(log); err == nil {
		t.Fatal("installed again although certutil was on PATH")
	}
}

// A distribution without a known package, and a user who is not root, leave trust pending with a reason.
func TestEnsureLocalTrustToolsNamesWhyItCannotInstall(t *testing.T) {
	fakeTrustToolHost(t, "plan9")
	if err := os.WriteFile(osReleasePath, []byte("ID=plan9\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureLocalTrustTools(t.Context()); err == nil || !strings.Contains(err.Error(), `"plan9"`) {
		t.Fatalf("unsupported distribution: %v", err)
	}
	trustToolsEuid = func() int { return 1000 }
	if err := ensureLocalTrustTools(t.Context()); err == nil || !strings.Contains(err.Error(), "privileged") {
		t.Fatalf("not root: %v", err)
	}
}

// installLocalTrust ensures the tools on every run and a system-store failure is the error it reports: the missing
// tools never hide it (the primary error is never replaced by the secondary one).
func TestInstallLocalTrustEnsuresToolsAndKeepsTheSystemError(t *testing.T) {
	previousEnsure, previousDirectory, previousRun := ensureTrustTools, linuxSystemTrustDirectory, runLinuxTrust
	t.Cleanup(func() {
		ensureTrustTools, linuxSystemTrustDirectory, runLinuxTrust = previousEnsure, previousDirectory, previousRun
	})
	ensured := 0
	ensureTrustTools = func(context.Context) error { ensured++; return errors.New("no package manager") }
	linuxSystemTrustDirectory = t.TempDir()
	systemFailure := errors.New("system store unavailable")
	runLinuxTrust = func(context.Context, string, ...string) ([]byte, error) { return nil, systemFailure }
	_, _, rootPEM := renewalFixture(t, 365)
	err := installLocalTrust(t.Context(), Config{}, rootPEM)
	if ensured != 1 || err == nil || strings.Contains(err.Error(), "no package manager") {
		t.Fatalf("ensured=%d err=%v", ensured, err)
	}
}
