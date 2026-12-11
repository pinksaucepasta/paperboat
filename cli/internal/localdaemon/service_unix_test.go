//go:build darwin || linux

package localdaemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
	"howett.net/plist"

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
			writeDeclarationFixture(t, platform, installer.DefinitionPath(), config.Executable, "daemon", "--config", config.ConfigPath, "--server", config.ServerURL)
			if server, err := declaredFlagAt(platform, installer.DefinitionPath(), "--server"); err != nil || server != config.ServerURL {
				t.Fatalf("declared server %q %v, want %q", server, err, config.ServerURL)
			}
		})
	}
}

// writeDeclarationFixture writes an installed service definition (0600) with the given program arguments: launchd's
// ProgramArguments or systemd's ExecStart words.
func writeDeclarationFixture(t *testing.T, platform, path string, words ...string) {
	t.Helper()
	var body []byte
	if platform == "darwin" {
		var err error
		body, err = plist.Marshal(struct {
			Label     string   `plist:"Label"`
			Arguments []string `plist:"ProgramArguments"`
		}{hostservice.DaemonLabel, words}, plist.XMLFormat)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		quoted := make([]string, len(words))
		for i, word := range words {
			quoted[i] = strconv.Quote(word)
		}
		body = []byte("[Service]\nExecStart=" + strings.Join(quoted, " ") + "\n")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}
