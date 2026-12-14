//go:build darwin || linux

package localdaemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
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

// writeDaemonDefinition writes the service definition file the removed Installer.Install used to publish, so the
// live readers and removers can be exercised against it.
func writeDaemonDefinition(t *testing.T, path, platform, executable, configPath, serverURL string) {
	t.Helper()
	var body string
	if platform == "darwin" {
		program := executable
		if resolved, err := endpointbinary.DaemonPathForRemoval(executable); err == nil {
			program = resolved
		}
		body = "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<plist version=\"1.0\"><dict><key>Label</key><string>" + hostservice.DaemonLabel + "</string><key>ProgramArguments</key><array><string>" + program + "</string><string>daemon</string>"
		if configPath != "" {
			body += "<string>--config</string><string>" + configPath + "</string>"
		}
		if serverURL != "" {
			body += "<string>--server</string><string>" + serverURL + "</string>"
		}
		body += "</array></dict></plist>\n"
	} else {
		body = "[Service]\nExecStart=\"" + executable + "\" \"daemon\""
		if configPath != "" {
			body += " \"--config\" \"" + configPath + "\""
		}
		if serverURL != "" {
			body += " \"--server\" \"" + serverURL + "\""
		}
		body += "\n"
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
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

func TestInstallServiceRejectsRelativeConfigAndUnsupportedPlatform(t *testing.T) {
	base := serviceConfig{Platform: "linux", Home: shorttemp.Dir(t), Executable: serviceExecutable(t), ConfigPath: "relative", Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": "/tmp"}, Runner: &serviceRunner{}}
	if _, err := newServiceInstaller(base); err == nil {
		t.Fatal("relative config path was accepted")
	}
	base.ConfigPath = ""
	base.Platform = "windows"
	if _, err := newServiceInstaller(base); err != hostservice.ErrUnsupportedPlatform {
		t.Fatalf("unsupported platform err=%v", err)
	}
}

func TestRemoveServiceStopsManagerBeforeDeletingDefinition(t *testing.T) {
	for _, platform := range []string{"darwin", "linux"} {
		t.Run(platform, func(t *testing.T) {
			home := shorttemp.Dir(t)
			runner := &serviceRunner{}
			config := serviceConfig{Platform: platform, Root: home, Home: home, Executable: serviceExecutable(t), Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": home}, Runner: runner}
			installer, err := newServiceInstaller(config)
			if err != nil {
				t.Fatal(err)
			}
			writeDaemonDefinition(t, installer.DefinitionPath(), platform, config.Executable, "", "")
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
			installer, err := newServiceInstaller(config)
			if err != nil {
				t.Fatal(err)
			}
			writeDaemonDefinition(t, installer.DefinitionPath(), platform, config.Executable, config.ConfigPath, config.ServerURL)
			if server, err := declaredFlagAt(platform, installer.DefinitionPath(), "--server"); err != nil || server != config.ServerURL {
				t.Fatalf("declared server %q %v, want %q", server, err, config.ServerURL)
			}
		})
	}
}
