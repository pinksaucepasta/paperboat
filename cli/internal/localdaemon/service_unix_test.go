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
	definition, err := serviceDefinition(serviceConfig{Platform: "linux", Home: "/root", Executable: serviceExecutable(t), Username: "test", Group: "staff", UID: 501, Environment: map[string]string{"HOME": "/root"}, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	installer, err := hostservice.New(definition)
	if err != nil {
		t.Fatal(err)
	}
	if got := installer.DefinitionPath(); got != "/etc/systemd/system/paperboatd.service" {
		t.Fatalf("root daemon definition = %q", got)
	}
}
