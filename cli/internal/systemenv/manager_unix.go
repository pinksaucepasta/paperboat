//go:build !windows

package systemenv

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// HostManager is the service manager of this scope: the systemd system manager or launchd for a
// machine-wide (root) install, the user's own systemd manager for a plain user's install, none in a
// container without an init (shells, pb exec/ssh and the dotenv file cover it there). A plain user on
// macOS gets none: launchd's environment is set by root (`launchctl setenv` from the user's daemon
// fails, P-06), so a user install reaches launchd jobs only through a machine-wide install.
func HostManager(e Env) Manager {
	switch {
	case e.GOOS == "darwin" && e.Home == "":
		return commandManager{set: func(n, v string) []string { return []string{"launchctl", "setenv", n, v} }, unset: func(n string) []string { return []string{"launchctl", "unsetenv", n} }}
	case e.GOOS == "darwin":
		return nil
	case e.Systemd() && e.Home == "":
		return systemdManager{}
	case e.Systemd():
		dir := ""
		if e.Getenv != nil {
			dir = e.Getenv("XDG_RUNTIME_DIR")
		}
		if dir == "" { // the daemon runs as a system unit with User=: no session environment
			dir = e.unix("run", "user", strconv.Itoa(os.Getuid()))
		}
		return userSystemdManager{runtimeDir: dir}
	}
	return nil
}

func admin() bool { return os.Geteuid() == 0 }

func run(args ...string) error { return runWithEnv(nil, args...) }

// runWithEnv runs args with extra environment entries added to this process's.
func runWithEnv(env []string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var stderr bytes.Buffer
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	if len(env) > 0 {
		command.Env = append(os.Environ(), env...)
	}
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		// Never the arguments: they carry values.
		return fmt.Errorf("%s %s: %w: %s", args[0], args[1], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type commandManager struct {
	set   func(name, value string) []string
	unset func(name string) []string
}

func (m commandManager) Set(values map[string]string) error {
	for _, name := range sortedNames(values) {
		if err := run(m.set(name, values[name])...); err != nil {
			return err
		}
	}
	return nil
}

func (m commandManager) Unset(names []string) error {
	for _, name := range names {
		if err := run(m.unset(name)...); err != nil {
			return err
		}
	}
	return nil
}

// systemdManager sets the manager environment now (the drop-in covers boots), so every unit started
// from now on gets the values without a daemon-reexec.
type systemdManager struct{}

func (systemdManager) Set(values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	args := []string{"systemctl", "set-environment"}
	for _, name := range sortedNames(values) {
		args = append(args, name+"="+values[name])
	}
	return run(args...)
}

func (systemdManager) Unset(names []string) error {
	if len(names) == 0 {
		return nil
	}
	return run(append([]string{"systemctl", "unset-environment"}, names...)...)
}

// userSystemdManager is a plain user's own systemd manager: `systemctl --user` units started from now
// on get the values. They go through systemctl's environment (import-environment), never its
// arguments, which other local users can read. With no manager running (the user has no session and
// no lingering) there is nothing to set: the user.conf.d drop-in covers its next start.
type userSystemdManager struct{ runtimeDir string }

func (m userSystemdManager) running() bool {
	_, err := os.Stat(filepath.Join(m.runtimeDir, "systemd", "private"))
	return err == nil
}

func (m userSystemdManager) Set(values map[string]string) error {
	if len(values) == 0 || !m.running() {
		return nil
	}
	env := []string{"XDG_RUNTIME_DIR=" + m.runtimeDir}
	names := sortedNames(values)
	for _, name := range names {
		env = append(env, name+"="+values[name])
	}
	return runWithEnv(env, append([]string{"systemctl", "--user", "import-environment"}, names...)...)
}

func (m userSystemdManager) Unset(names []string) error {
	if len(names) == 0 || !m.running() {
		return nil
	}
	return runWithEnv([]string{"XDG_RUNTIME_DIR=" + m.runtimeDir}, append([]string{"systemctl", "--user", "unset-environment"}, names...)...)
}
