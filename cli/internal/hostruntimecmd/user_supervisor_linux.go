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
func startUserSupervisorDetached(ctx context.Context, serverURL string) error {
	executable, err := os.Executable()
	if err == nil {
		executable, err = filepath.EvalSymlinks(executable)
	}
	if err != nil {
		return err
	}
	definition, err := userSupervisorDefinition(os.Getenv, executable, serverURL)
	if err != nil {
		return err
	}
	return service.DetachedController{Definition: definition}.Start(ctx, "")
}

// userSupervisorDefinition writes the unit the detached supervisor starts from and returns its path.
func userSupervisorDefinition(environ func(string) string, executable, serverURL string) (string, error) {
	home := environ("HOME")
	if !filepath.IsAbs(home) || !filepath.IsAbs(executable) {
		return "", errors.New("the Paperboat machine service needs HOME and an absolute pb path")
	}
	stateBase := filepath.Join(home, ".local", "state")
	if base := environ("XDG_STATE_HOME"); filepath.IsAbs(base) {
		stateBase = base
	}
	directory := filepath.Join(filepath.Clean(stateBase), "paperboat-container")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return "", err
	}
	runtimeRoot, err := helperconfig.DefaultStateRoot(environ)
	if err != nil {
		return "", err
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
	path := filepath.Join(directory, "supervisor.service")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return "", err
	}
	return path, os.Chmod(path, 0o600)
}
