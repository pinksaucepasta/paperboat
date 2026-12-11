//go:build darwin || linux

package localdaemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"

	hostservice "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

type serviceRunner struct {
	calls          []string
	launchdRunning bool
}

func (r *serviceRunner) Run(_ context.Context, name string, arguments ...string) error {
	r.calls = append(r.calls, strings.Join(append([]string{name}, arguments...), " "))
	if name == "launchctl" && len(arguments) > 0 {
		switch arguments[0] {
		case "bootstrap", "kickstart":
			r.launchdRunning = true
		case "bootout":
			r.launchdRunning = false
		case "print":
			if !r.launchdRunning {
				return &hostservice.CommandError{Tool: name, Output: "could not find service", Cause: os.ErrNotExist}
			}
		}
	}
	return nil
}

func serviceExecutable(t *testing.T) string {
	t.Helper()
	path := filepath.Join(shorttemp.Dir(t), "pb")
	if err := os.WriteFile(path, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDaemonServiceIsSystemUnit(t *testing.T) {
	runner := &serviceRunner{}
	installer, err := newServiceInstaller(serviceConfig{Platform: "linux", Home: "/root", Executable: serviceExecutable(t), Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": "/root"}, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if got := installer.DefinitionPath(); got != "/etc/systemd/system/paperboatd.service" {
		t.Fatalf("root daemon definition = %q", got)
	}
}

func TestInstallerUninstallStopsManagerBeforeDeletingDefinition(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			home := shorttemp.Dir(t)
			runner := &serviceRunner{}
			config := serviceConfig{Platform: platform, Root: home, Home: home, Executable: serviceExecutable(t), Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": home}, Runner: runner}
			installer, err := newServiceInstaller(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := installer.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			runner.calls = nil
			if err := installer.Uninstall(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(installer.DefinitionPath()); !os.IsNotExist(err) {
				t.Fatalf("definition remains: %v", err)
			}
			joined := strings.Join(runner.calls, "\n")
			if platform == "linux" && !strings.Contains(joined, "systemctl disable --now paperboatd.service") {
				t.Fatalf("linux calls=%s", joined)
			}
			if platform == "darwin" && !strings.Contains(joined, "launchctl bootout system/"+hostservice.DaemonLabel) {
				t.Fatalf("darwin calls=%s", joined)
			}
		})
	}
}

// A reinstall that selects no server keeps the one the service was paired with (macOS, 2026-11-13: the second pb install
// rewrote the declaration with the default server and the daemon lost the account's session).
func TestDeclaredFlagAtReadsTheInstalledServer(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			home := shorttemp.Dir(t)
			config := serviceConfig{Platform: platform, Root: home, Home: home, Executable: serviceExecutable(t), ConfigPath: filepath.Join(home, "config.json"), ServerURL: "https://api.paperboat.test", Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": home}, Runner: &serviceRunner{}}
			setup, err := newServiceInstaller(config)
			if err != nil {
				t.Fatal(err)
			}
			if err := setup.Install(context.Background()); err != nil {
				t.Fatal(err)
			}
			installer, err := newServiceInstaller(config)
			if err != nil {
				t.Fatal(err)
			}
			if server, err := declaredFlagAt(platform, installer.DefinitionPath(), "--server"); err != nil || server != config.ServerURL {
				t.Fatalf("declared server %q %v, want %q", server, err, config.ServerURL)
			}
		})
	}
}
