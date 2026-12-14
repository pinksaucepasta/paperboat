package hostruntimecmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

func userSupervisorEnvironment(t *testing.T) func(string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	environment := map[string]string{"HOME": home, "XDG_STATE_HOME": filepath.Join(home, ".local", "state")}
	t.Setenv("XDG_STATE_HOME", environment["XDG_STATE_HOME"])
	return func(key string) string { return environment[key] }
}

// pb login/pair (non-root, no systemd) start the detached supervisor from a unit: the same pb daemon --foreground,
// on the state root they enrolled into (main 15fc66e584 TestUserSupervisorDefinitionRunsForegroundOnTheLoginState).
func TestUserSupervisorDefinitionRunsForegroundOnTheLoginState(t *testing.T) {
	path, err := userSupervisorDefinition(userSupervisorEnvironment(t), "/opt/pb/pb", "https://api.example.test/", "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := "[Service]\nExecStart=\"/opt/pb/pb\" \"daemon\" \"--foreground\"\n" +
		"Environment=\"PAPERBOAT_RUNTIME_STATE_ROOT=" + statedir.RuntimeDir() + "\"\n" +
		"Environment=\"PAPERBOAT_CONTROL_URL=https://api.example.test\"\n"
	if string(body) != want {
		t.Fatalf("unit = %q\nwant %q", body, want)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o600 {
		t.Fatalf("unit mode %v", info.Mode().Perm())
	}
}

// pb pair --state-root enrolls into its own root: the supervisor's unit names that root, not the default one (main
// 15fc66e584 TestUserSupervisorDefinitionNamesThePairingStateRoot).
func TestUserSupervisorDefinitionNamesThePairingStateRoot(t *testing.T) {
	environ := userSupervisorEnvironment(t)
	custom := filepath.Join(environ("HOME"), "data", "state")
	path, err := userSupervisorDefinition(environ, "/opt/pb/pb", "", custom)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "Environment=\"PAPERBOAT_RUNTIME_STATE_ROOT="+custom+"\"\n") ||
		strings.Contains(string(body), statedir.RuntimeDir()) {
		t.Fatalf("unit = %q, want state root %s only", body, custom)
	}
}

// Ported from the deleted renderSystemd service test onto the live
// userSupervisorDefinition writer: a spaced executable and state root must stay
// one quoted ExecStart word and one quoted Environment value.
func TestServiceDefinitionsSafelyPreservePathsWithSpaces(t *testing.T) {
	path, err := userSupervisorDefinition(userSupervisorEnvironment(t),
		"/home/test/Application Support/Paperboat", "", "/home/test/Application Support")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `ExecStart="/home/test/Application Support/Paperboat"`) ||
		!strings.Contains(string(body), `Environment="PAPERBOAT_RUNTIME_STATE_ROOT=/home/test/Application Support"`) {
		t.Fatalf("definition did not quote spaced values: %s", body)
	}
}

// Ported from the deleted renderSystemd escaping test onto
// userSupervisorDefinition: % and $ in the executable and state root are doubled
// so systemd neither expands specifiers nor environment variables in them.
func TestSystemdDefinitionEscapesSpecifiersAndEnvironmentExpansion(t *testing.T) {
	path, err := userSupervisorDefinition(userSupervisorEnvironment(t),
		"/opt/pb%stable$TOKEN", "", "/home/test/$HOME%h")
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `ExecStart="/opt/pb%%stable$$TOKEN"`) ||
		!strings.Contains(string(body), `Environment="PAPERBOAT_RUNTIME_STATE_ROOT=/home/test/$$HOME%%h"`) {
		t.Fatalf("unsafe systemd escaping:\n%s", body)
	}
}
