//go:build !windows

package systemenv

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// HostManager is the service manager of this machine for a machine-wide (root) install: systemd when
// it runs, launchd on macOS, none in a container without an init (shells, pb exec/ssh and the dotenv
// file cover it there). A plain user's install gets none: the service managers' environment is root's
// to set (`launchctl setenv` from the user's daemon fails, P-06); the root host runtime applies the
// recipe ENV machine-wide.
func HostManager(e Env) Manager {
	switch {
	case e.Home != "":
		return nil
	case e.GOOS == "darwin":
		return commandManager{set: func(n, v string) []string { return []string{"launchctl", "setenv", n, v} }, unset: func(n string) []string { return []string{"launchctl", "unsetenv", n} }}
	case e.Systemd():
		return systemdManager{}
	}
	return nil
}

func admin() bool { return os.Geteuid() == 0 }

// run runs one service-manager command within the change's budget and commandCap; once the budget is
// spent it does not start.
func run(budget context.Context, args ...string) error {
	if err := budgetSpent(budget); err != nil {
		return fmt.Errorf("%s %s: %w", args[0], args[1], err)
	}
	ctx, cancel := context.WithTimeout(budget, commandCap)
	defer cancel()
	var stderr bytes.Buffer
	command := exec.CommandContext(ctx, args[0], args[1:]...)
	command.Stderr = &stderr
	command.WaitDelay = time.Second // a killed command's children must not hold the lock past the budget
	if err := command.Run(); err != nil {
		// Never the arguments: they carry values.
		if budgetErr := budgetSpent(ctx); budgetErr != nil {
			return fmt.Errorf("%s %s: %w", args[0], args[1], budgetErr)
		}
		return fmt.Errorf("%s %s: %w: %s", args[0], args[1], err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

type commandManager struct {
	set   func(name, value string) []string
	unset func(name string) []string
}

func (m commandManager) Set(ctx context.Context, values map[string]string) error {
	for _, name := range sortedNames(values) {
		if err := run(ctx, m.set(name, values[name])...); err != nil {
			return err
		}
	}
	return nil
}

func (m commandManager) Unset(ctx context.Context, names []string) error {
	for _, name := range names {
		if err := run(ctx, m.unset(name)...); err != nil {
			return err
		}
	}
	return nil
}

// systemdManager sets the manager environment now (the drop-in covers boots), so every unit started
// from now on gets the values without a daemon-reexec.
type systemdManager struct{}

func (systemdManager) Set(ctx context.Context, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	args := []string{"systemctl", "set-environment"}
	for _, name := range sortedNames(values) {
		args = append(args, name+"="+values[name])
	}
	return run(ctx, args...)
}

func (systemdManager) Unset(ctx context.Context, names []string) error {
	if len(names) == 0 {
		return nil
	}
	return run(ctx, append([]string{"systemctl", "unset-environment"}, names...)...)
}
