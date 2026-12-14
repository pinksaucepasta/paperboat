//go:build linux

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Old detachedLauncher (5de27f71b6 install_running_unix.go:491): the Linux install step runs as a transient systemd
// service, so closing the terminal (sudo-rs kills its child) cannot leave a half install; the login user travels as
// SUDO_UID because the service starts with a clean environment.
func TestPrivilegedInstallStepRunsDetachedUnderSystemd(t *testing.T) {
	launcher := filepath.Join(t.TempDir(), "systemd-run")
	if err := os.WriteFile(launcher, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	version := "systemd 255 (255.4-1ubuntu8)\n+PAM +AUDIT"
	previousRun, previousVersion, previousBooted := systemdRun, systemdRunVersion, systemdBooted
	t.Cleanup(func() { systemdRun, systemdRunVersion, systemdBooted = previousRun, previousVersion, previousBooted })
	systemdRun, systemdRunVersion, systemdBooted = launcher, func() string { return version }, func() bool { return true }

	detached := []string{launcher, "--quiet", "--wait", "--pipe", "--collect", "--property=KillMode=process", "--unit=paperboat-install-u1000.service", "/usr/bin/env", "SUDO_UID=1000", "HOME=/root"}
	command := privilegedInstallCommand(context.Background(), 1000, "/root", "1000", "/usr/local/bin/pb", "__runtime-service", "install")
	if want := append([]string{"/usr/bin/sudo", "-H", "--"}, detached...); !slices.Equal(command.Args[:len(want)], want) {
		t.Fatalf("sudo step args = %q, want prefix %q", command.Args, want)
	}
	if got := command.Args[len(command.Args)-3:]; !slices.Equal(got, []string{"/usr/local/bin/pb", "__runtime-service", "install"}) {
		t.Fatalf("the step itself = %q", got)
	}

	t.Setenv("SUDO_UID", "1000") // `sudo pb install`: pb is root, the login user is sudo's
	command = privilegedInstallCommand(context.Background(), 0, "/root", "0", "/usr/local/bin/pb", "__runtime-service", "install")
	detached[6] = "--unit=paperboat-install-u0.service"
	if !slices.Equal(command.Args[:len(detached)], detached) {
		t.Fatalf("root step args = %q, want prefix %q", command.Args, detached)
	}

	for name, change := range map[string]func(){
		"systemd older than 236": func() { version = "systemd 235" },
		"no booted systemd":      func() { systemdBooted = func() bool { return false } },
	} {
		t.Run(name, func(t *testing.T) {
			change()
			command := privilegedInstallCommand(context.Background(), 1000, "/root", "1000", "/usr/local/bin/pb", "__runtime-service", "install")
			if slices.Contains(command.Args, launcher) || slices.Contains(command.Args, "SUDO_UID=1000") {
				t.Fatalf("args = %q: the step must stay a plain sudo child", command.Args)
			}
		})
	}
	version, systemdBooted = "systemd 255", func() bool { return true }
	command = privilegedInstallCommand(context.Background(), 1000, "/root", "1000", "/usr/bin/install", "-m", "0755", "a", "b")
	if slices.Contains(command.Args, launcher) {
		t.Fatalf("only the install step is detached: %q", command.Args)
	}
}
