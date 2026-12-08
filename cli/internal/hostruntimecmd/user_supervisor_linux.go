package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	helperconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
)

// startUserSupervisorDetached runs `pb daemon --foreground` (user mode) as a detached process, on the state root
// pb login/pair enrolled into, through the same DetachedController that runs the user daemon: a unit file beside
// the supervisor's state names the command, a pid file keeps it to one instance however often login runs.
func startUserSupervisorDetached(ctx context.Context, serverURL, stateRoot string) error {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return err
	}
	definition, err := userSupervisorDefinition(os.Getenv, executable, serverURL, stateRoot)
	if err != nil {
		return err
	}
	return service.DetachedController{Definition: definition}.Start(ctx, "")
}

// userSupervisorDefinition writes the unit the detached supervisor starts from and returns its path. stateRoot is the
// root the pairing enrolled into (pb pair --state-root or PAPERBOAT_RUNTIME_STATE_ROOT); empty is the default one. A
// unit naming the default root while the pairing enrolled elsewhere supervised an empty state.
func userSupervisorDefinition(environ func(string) string, executable, serverURL, stateRoot string) (string, error) {
	path, err := userSupervisorPath(environ)
	if err != nil || !filepath.IsAbs(executable) {
		return "", errors.New("the Paperboat machine service needs HOME and an absolute pb path")
	}
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	runtimeRoot := stateRoot
	if runtimeRoot == "" {
		var err error
		if runtimeRoot, err = helperconfig.DefaultStateRoot(environ); err != nil {
			return "", err
		}
	}
	quote := func(value string) string {
		value = strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(value)
		return `"` + value + `"`
	}
	lines := []string{"[Service]", "ExecStart=" + quote(executable) + " " + quote("daemon") + " " + quote("--foreground")}
	environment := map[string]string{"PAPERBOAT_RUNTIME_STATE_ROOT": runtimeRoot}
	if strings.HasPrefix(serverURL, "https://") {
		environment["PAPERBOAT_CONTROL_URL"] = strings.TrimRight(serverURL, "/")
	}
	for _, key := range []string{"PAPERBOAT_RUNTIME_STATE_ROOT", "PAPERBOAT_CONTROL_URL"} {
		if value, ok := environment[key]; ok {
			lines = append(lines, "Environment="+quote(key+"="+value))
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o600)
}

// userSupervisorPath is the detached supervisor's unit file: <XDG state>/paperboat-container/supervisor.service.
func userSupervisorPath(environ func(string) string) (string, error) {
	home := environ("HOME")
	if !filepath.IsAbs(home) {
		return "", errors.New("HOME is not an absolute path")
	}
	stateBase := filepath.Join(home, ".local", "state")
	if base := environ("XDG_STATE_HOME"); filepath.IsAbs(base) {
		stateBase = base
	}
	return filepath.Join(filepath.Clean(stateBase), "paperboat-container", "supervisor.service"), nil
}

// RemoveUserSupervisor stops the detached user supervisor that pb login/pair started for a non-root install without
// systemd, with the rest of its process group (hostd, its worker, the session owner), and removes its directory.
// Uninstall never stopped it (golden G-07 userbox: four pb processes and the user's state survived an uninstall
// that reported success). Nothing to do when it was never set up.
func RemoveUserSupervisor(ctx context.Context) error {
	return removeUserSupervisor(ctx, os.Getenv)
}

func removeUserSupervisor(ctx context.Context, environ func(string) string) error {
	path, err := userSupervisorPath(environ)
	if err != nil {
		return nil
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		// A supervisor started in a terminal, by an entrypoint or by pb daemon start writes no unit, but leaves its
		// state (hostd token, sshd host keys) that a later supervisor reuses. Remove it unless one still runs.
		if NoSystemd() && !supervisorStillRunning() {
			return purgeLeftoverForeground()
		}
		return nil
	}
	if err := (service.DetachedController{Definition: path, StopGroup: true}).Remove(ctx, ""); err != nil {
		return err
	}
	return os.RemoveAll(filepath.Dir(path))
}

// supervisorStillRunning reports a supervisor holding its lock; a variable for tests.
var supervisorStillRunning = foregroundRunning

// purgeLeftoverForeground removes a unit-less supervisor's state; a variable for tests.
var purgeLeftoverForeground = purgeForegroundLayout
