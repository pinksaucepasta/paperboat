//go:build darwin || linux

package localdaemon

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// The service gets PAPERBOAT_CONFIG so the daemon resolves the same credential directory as the command
// that installed it (and its keychain check).
func TestCurrentUserServiceConfigKeepsConfigPath(t *testing.T) {
	t.Setenv(config.EnvConfigPath, "/srv/pb/config.json")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service, err := currentUserServiceConfig(executable)
	if err != nil {
		t.Skipf("service config not resolvable for the test binary: %v", err)
	}
	if service.Environment[config.EnvConfigPath] != "/srv/pb/config.json" {
		t.Fatalf("service environment = %v", service.Environment)
	}
	t.Chdir(shorttemp.Dir(t))
	t.Setenv(config.EnvConfigPath, "pb.json ")
	if service, err = currentUserServiceConfig(executable); err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.Abs("pb.json "); service.Environment[config.EnvConfigPath] != want {
		t.Fatalf("relative config = %q, want %q", service.Environment[config.EnvConfigPath], want)
	}
}

// Hydrogen, 12-08: a daemon started by pb login inside a container lost PAPERBOAT_USER_MODE, so its container-mode
// branches never ran. The service environment carries it from the supervisor's children.
func TestCurrentUserServiceConfigKeepsContainerMode(t *testing.T) {
	t.Setenv(usermode.Env, "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service, err := currentUserServiceConfig(executable)
	if err != nil {
		t.Skipf("service config not resolvable for the test binary: %v", err)
	}
	if service.Environment[usermode.Env] != "1" {
		t.Fatalf("service environment = %v", service.Environment)
	}
	t.Setenv(usermode.Env, "")
	if service, err = currentUserServiceConfig(executable); err != nil {
		t.Fatal(err)
	}
	if service.Environment[usermode.Env] != "" {
		t.Fatalf("container mode leaked: %v", service.Environment)
	}
}

// pb login in a systemd-less container may start the daemon before the supervisor holds its lock.
func TestContainerServiceConfigDeclaresContainerMode(t *testing.T) {
	t.Setenv(usermode.Env, "")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	service, err := containerServiceConfig(executable, "", "https://rehearsal.example")
	if err != nil {
		t.Skipf("service config not resolvable for the test binary: %v", err)
	}
	if service.Environment[usermode.Env] != "1" {
		t.Fatalf("container service environment = %v", service.Environment)
	}
}
