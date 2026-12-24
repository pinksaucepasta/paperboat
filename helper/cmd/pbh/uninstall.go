package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/database"
	"github.com/pinksaucepasta/paperboat/relay/selfhost"
	"github.com/pinksaucepasta/paperboat/shared/installation"
)

func uninstall(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	removeData := fs.Bool("remove-data", false, "also delete protected identity, credentials and configuration")
	yes := fs.Bool("yes", false, "with --remove-data: delete without asking")
	if done, err := parseFlags(fs, args, out); done {
		return err
	}
	if fs.NArg() != 0 {
		return usage("unexpected uninstall arguments")
	}
	ask := *removeData && !*yes
	if ask && confirmInput() == nil {
		return usage("not a terminal: add --yes to delete the data without asking")
	}
	if !isRoot() {
		return elevate(ctx, append([]string{"uninstall"}, args...), out)
	}
	if ask && !askYes(confirmInput(), out, "Delete everything Paperboat keeps on this machine (identity, keys, settings, files and the database pbh made)? This cannot be undone.") {
		fmt.Fprintln(out, "Nothing changed.")
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, serviceCommandTimeout+45*time.Second) // the stop drains the edge
	defer cancel()
	return runUninstall(ctx, uninstallEnvFor(), *removeData, out)
}

// isRoot, uninstallEnvFor and confirmInput are what the command line wires to the real host; tests replace them.
var (
	isRoot          = func() bool { return os.Geteuid() == 0 }
	elevate         = elevated
	uninstallEnvFor = defaultUninstallEnv
	confirmInput    = func() io.Reader { // nil without a terminal to ask on
		if !isTerminal(os.Stdin) {
			return nil
		}
		return os.Stdin
	}
)

// uninstallEnv is everything uninstall touches outside its own logic, so a test points it at a temp tree and fakes
// the commands.
type uninstallEnv struct {
	systemctl, run      commander
	unitDir, runtimeDir string
	paths               hostPaths
	binaries, binary    string
	teardown            func(context.Context) error
	removeLogs          func(context.Context, io.Writer) error
	removeLocal         func() error
}

func defaultUninstallEnv() uninstallEnv {
	return uninstallEnv{
		systemctl: systemctlCommander, run: execCommander,
		unitDir: systemUnitDir, runtimeDir: systemdRuntimeDir,
		paths: defaultHostPaths(defaultState), binaries: defaultBinaries, binary: "/usr/local/bin/pbh",
		teardown: func(ctx context.Context) error {
			var err error
			if containers.ServerInstalled(defaultState) || containers.PagesInstalled(defaultState) {
				err = containers.TeardownServer(ctx, defaultState, false)
			}
			if databaseIsOurs() {
				err = errors.Join(err, database.Uninstall(ctx, true))
			}
			if !containers.ServerInstalled(defaultState) || nodeInstalled(defaultState) {
				err = errors.Join(err, containers.Teardown(ctx, defaultState))
			}
			return err
		},
		removeLogs: containers.RemoveJournalSetup,
		removeLocal: func() error {
			if _, err := containers.LoadMachine(defaultState); containers.ServerInstalled(defaultState) || databaseIsOurs() || !errors.Is(err, os.ErrNotExist) {
				return removeMainLocal(defaultState)
			}
			return errors.Join(database.ForgetMachineKeys(), selfhost.RemoveLocal(defaultState))
		},
	}
}

// databaseIsOurs reports whether pbh runs the database on this machine, or began to: after a restore that failed there is a
// database and no settings file.
func databaseIsOurs() bool {
	return database.Installed() || slices.Contains(strings.Split(strings.ReplaceAll(pbhSetting(installation.PartsHere), " ", ""), ","), string(installation.Database))
}

// removeMainLocal deletes what a main machine keeps: the proxy's certificates, the settings and the state directory.
// A database pbh made goes too; one the owner brought is never touched.
func removeMainLocal(dir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := containers.TeardownServer(ctx, dir, true); err != nil {
		return err
	}
	if databaseIsOurs() {
		if err := database.Uninstall(ctx, false); err != nil {
			return err
		}
	}
	if err := database.ForgetMachineKeys(); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(filepath.Dir(settingsPath), restoredFiles)); err != nil {
		return err
	}
	if err := os.Remove(settingsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	_ = os.Remove(containers.SitesFolder)
	_ = os.Remove(filepath.Dir(settingsPath)) // only when nothing else is in it
	return os.RemoveAll(dir)
}

// runUninstall is safe to rerun: a step that already happened is skipped, a failed one leaves what a rerun needs.
func runUninstall(ctx context.Context, env uninstallEnv, removeData bool, out io.Writer) error {
	last := "Remove this node in the console too: Network, its region, the node, Remove."
	if m, err := containers.LoadMachine(filepath.Dir(env.paths.record)); err == nil && !slices.Contains(m.Parts, installation.Server) {
		last = "Remove this machine in the admin panel too: Main servers, the machine, Remove machine."
	}
	touched, err := stopServices(ctx, env.systemctl, env.unitDir)
	if err != nil {
		return err
	}
	if err := removeHostNetwork(ctx, env.run, env.paths, out); err != nil {
		return err
	}
	if err := env.teardown(ctx); err != nil {
		return err
	}
	if err := env.removeLogs(ctx, out); err != nil {
		return withMessage("removing pbh's log settings failed; fix the cause and rerun pbh uninstall", err)
	}
	removed, err := removeMainUnit(ctx, env.systemctl, env.unitDir)
	if err != nil {
		return err
	}
	if err := reloadSystemd(ctx, env.systemctl, touched || removed, env.runtimeDir); err != nil {
		return err
	}
	if err := os.RemoveAll(env.binaries); err != nil {
		return err
	}
	if err := os.Remove(env.binary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if removeData {
		if err := env.removeLocal(); err != nil {
			return err
		}
		fmt.Fprintln(out, "Self-host containers, service and local data removed.")
	} else {
		fmt.Fprintln(out, "Self-host containers and service removed; protected identity, credentials and configuration retained for reinstall.")
	}
	if left, _ := os.ReadDir(containers.SitesFolder); len(left) > 0 {
		fmt.Fprintf(out, "The files of your other websites stay in %s; nothing serves them now.\n", containers.SitesFolder)
	}
	fmt.Fprintln(out, last)
	return nil
}

const (
	systemUnitDir    = "/etc/systemd/system"
	selfhostUnitName = "paperboat-selfhost.service"
)

// stopServices stops the service so nothing starts the node again. An absent unit is an expected state on a rerun;
// touched reports it existed.
func stopServices(ctx context.Context, run commander, unitDir string) (touched bool, err error) {
	exists, err := unitExists(filepath.Join(unitDir, selfhostUnitName))
	if err != nil || !exists {
		return false, err
	}
	if _, err := run(ctx, "systemctl", "stop", selfhostUnitName); err != nil {
		return true, fmt.Errorf("%w: %w", commandError("could not stop self-host service; rerun pbh uninstall after fixing the cause"), err)
	}
	return true, nil
}

// removeMainUnit disables and deletes the service unit if it is still there.
func removeMainUnit(ctx context.Context, run commander, unitDir string) (bool, error) {
	path := filepath.Join(unitDir, selfhostUnitName)
	exists, err := unitExists(path)
	if err != nil || !exists {
		return false, err
	}
	if _, err := run(ctx, "systemctl", "disable", selfhostUnitName); err != nil {
		return true, fmt.Errorf("%w: %w", commandError("could not disable the self-host service; containers and firewall rules are already removed, rerun pbh uninstall"), err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return true, err
	}
	return true, nil
}

// systemctlCommander runs systemctl under the uninstall deadline itself (execCommander caps a command at 20 s,
// which is for host-network commands).
func systemctlCommander(ctx context.Context, name string, args ...string) (string, error) {
	out, err := localeC(exec.CommandContext(ctx, name, args...)).CombinedOutput()
	return string(out), err
}

// systemdRuntimeDir exists while systemd is the running init.
const systemdRuntimeDir = "/run/systemd/system"

// reloadSystemd reloads unit files after units were removed, and also on a rerun where an earlier reload failed
// after the files were gone; a host without systemd (--no-service) has nothing to reload.
func reloadSystemd(ctx context.Context, run commander, unitsRemoved bool, runtimeDir string) error {
	if !unitsRemoved {
		if _, err := os.Stat(runtimeDir); err != nil {
			return nil
		}
	}
	if _, err := run(ctx, "systemctl", "daemon-reload"); err != nil {
		return fmt.Errorf("%w: %w", commandError("could not reload systemd; rerun pbh uninstall"), err)
	}
	return nil
}

// unitExists is false only when the file is absent; any other stat failure is an error, not "nothing to do".
func unitExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
