package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A rerun after the unit was removed has nothing to stop and nothing to reload.
func TestUninstallStopsTheServiceAndSkipsAnAbsentUnit(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, selfhostUnitName), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeHost(t, "60000 65535")
	f.answers = map[string]string{"systemctl stop " + selfhostUnitName: "", "systemctl disable " + selfhostUnitName: ""}
	touched, err := stopServices(t.Context(), f.run, dir)
	if err != nil || !touched || strings.Join(f.calls, "|") != "systemctl stop "+selfhostUnitName {
		t.Fatalf("touched %v err %v calls %q", touched, err, f.calls)
	}
	if removed, err := removeMainUnit(t.Context(), f.run, dir); err != nil || !removed {
		t.Fatalf("removed %v err %v", removed, err)
	}
	f.calls = nil
	touched, err = stopServices(t.Context(), f.run, dir)
	removed, err2 := removeMainUnit(t.Context(), f.run, dir)
	if err != nil || err2 != nil || touched || removed || len(f.calls) != 0 {
		t.Fatalf("rerun: touched %v removed %v errs %v %v calls %v", touched, removed, err, err2, f.calls)
	}
}

// A stat failure other than "absent" stops uninstall instead of being read as nothing to do.
func TestUninstallTreatsAStatFailureAsAnError(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeHost(t, "60000 65535")
	if _, err := stopServices(t.Context(), f.run, notADir); err == nil {
		t.Fatal("a stat failure (the unit directory is a file) was treated as no units")
	}
}

// A reload that failed after the unit files were deleted is retried on the next run on a systemd host, and a
// host without systemd (--no-service) is never asked to reload.
func TestReloadSystemdRetriesWhereSystemdRunsAndSkipsWhereItDoesNot(t *testing.T) {
	f := newFakeHost(t, "60000 65535")
	f.answers = map[string]string{"systemctl daemon-reload": ""}
	runtime := t.TempDir()
	if err := reloadSystemd(t.Context(), f.run, false, runtime); err != nil || f.called("systemctl daemon-reload") != 1 {
		t.Fatalf("rerun on a systemd host: err %v calls %v", err, f.calls)
	}
	f.calls = nil
	if err := reloadSystemd(t.Context(), f.run, false, filepath.Join(runtime, "absent")); err != nil || len(f.calls) != 0 {
		t.Fatalf("no-service host: err %v calls %v", err, f.calls)
	}
	if err := reloadSystemd(t.Context(), f.run, true, filepath.Join(runtime, "absent")); err != nil || f.called("systemctl daemon-reload") != 1 {
		t.Fatalf("units removed: err %v calls %v", err, f.calls)
	}
	failing := newFakeHost(t, "60000 65535") // reload not answered: fails
	if err := reloadSystemd(t.Context(), failing.run, true, runtime); err == nil || !strings.Contains(err.Error(), "rerun pbh uninstall") {
		t.Fatalf("err %v", err)
	}
}

// The whole uninstall, rerun after a failure at its last systemd step: the first run removes the units and fails to
// reload, the second still reloads (systemd is running), nothing is torn down twice, and every file is gone.
func TestUninstallRetryAfterAFailedReloadAtTheEntryPoint(t *testing.T) {
	root := t.TempDir()
	unitDir, runtimeDir, binaries, binary := filepath.Join(root, "units"), filepath.Join(root, "run"), filepath.Join(root, "lib"), filepath.Join(root, "pbh")
	for _, d := range []string{unitDir, runtimeDir, binaries} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{selfhostUnitName} {
		if err := os.WriteFile(filepath.Join(unitDir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(binary, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	f := newFakeHost(t, "60000 65535")
	var systemctl []string
	reloadFails := true
	logsRemoved := 0
	env := uninstallEnv{
		systemctl: func(_ context.Context, name string, args ...string) (string, error) {
			line := strings.Join(append([]string{name}, args...), " ")
			systemctl = append(systemctl, line)
			if line == "systemctl daemon-reload" && reloadFails {
				return "", errors.New("Failed to connect to bus")
			}
			return "", nil
		},
		run: f.run, unitDir: unitDir, runtimeDir: runtimeDir,
		paths: f.paths, binaries: binaries, binary: binary,
		teardown: func(context.Context) error { return nil }, removeLocal: func() error { return nil },
		removeLogs: func(context.Context, io.Writer) error { logsRemoved++; return nil },
	}
	err := runUninstall(t.Context(), env, false, &strings.Builder{})
	if logsRemoved != 1 {
		t.Fatalf("uninstall removed pbh's log settings %d times, want once", logsRemoved)
	}
	if err == nil || !strings.Contains(err.Error(), "rerun pbh uninstall") {
		t.Fatalf("first run: %v", err)
	}
	for _, name := range []string{selfhostUnitName} {
		if _, statErr := os.Stat(filepath.Join(unitDir, name)); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s survived the first run: %v", name, statErr)
		}
	}
	if _, statErr := os.Stat(binaries); statErr != nil {
		t.Fatalf("binaries removed although the reload failed: %v", statErr)
	}
	systemctl = nil
	reloadFails = false
	var out strings.Builder
	if err := runUninstall(t.Context(), env, false, &out); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if strings.Join(systemctl, "|") != "systemctl daemon-reload" {
		t.Fatalf("retry ran %q, want only the reload", systemctl)
	}
	for _, gone := range []string{binaries, binary} {
		if _, statErr := os.Stat(gone); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s survived the retry: %v", gone, statErr)
		}
	}
	if !strings.Contains(out.String(), "Remove this node in the console too") {
		t.Fatalf("output %q", out.String())
	}
}

// The command line: arguments are checked, a non-root run re-executes under sudo and removes nothing itself, and
// with root the real wiring runs the flow; --remove-data (with its confirmation) deletes the local data, a plain
// uninstall keeps it.
func TestUninstallCommandLineWiring(t *testing.T) {
	root := t.TempDir()
	newEnv := func(removed *int, removeErr error) uninstallEnv {
		f := newFakeHost(t, "60000 65535")
		unitDir := filepath.Join(root, "units"+fmt.Sprint(*removed))
		_ = os.MkdirAll(unitDir, 0o755)
		return uninstallEnv{
			systemctl: func(context.Context, string, ...string) (string, error) { return "", nil }, run: f.run,
			unitDir: unitDir, runtimeDir: filepath.Join(root, "no-systemd"), paths: f.paths,
			binaries: filepath.Join(root, "lib"), binary: filepath.Join(root, "pbh"),
			teardown: func(context.Context) error { return nil }, removeLocal: func() error { *removed++; return removeErr },
			removeLogs: func(context.Context, io.Writer) error { return nil },
		}
	}
	defer func(r func() bool, e func() uninstallEnv, c func() io.Reader, s func() bool) {
		isRoot, uninstallEnvFor, confirmInput, serverHere = r, e, c, s
	}(isRoot, uninstallEnvFor, confirmInput, serverHere)
	serverHere = func() bool { return false }
	for name, test := range map[string]struct {
		args        []string
		wantRemoved int
		wantErr     string
		removeErr   error
		wantOutput  string
		answer      string // typed on the terminal; "" is no terminal
	}{
		"keeps data":           {args: nil, wantOutput: "retained for reinstall"},
		"removes data":         {args: []string{"--remove-data", "--yes"}, wantRemoved: 1, wantOutput: "local data removed"},
		"asks and is told yes": {args: []string{"--remove-data"}, answer: "y\n", wantRemoved: 1, wantOutput: "local data removed"},
		"asks and is told no":  {args: []string{"--remove-data"}, answer: "\n", wantOutput: "Nothing changed."},
		"no terminal, no yes":  {args: []string{"--remove-data"}, wantErr: "--yes"},
		"stray argument":       {args: []string{"extra"}, wantErr: "unexpected uninstall arguments"},
		"data removal fails":   {args: []string{"--remove-data", "--yes"}, wantRemoved: 1, removeErr: errors.New("disk error"), wantErr: "disk error"},
	} {
		removed := 0
		confirmInput = func() io.Reader {
			if test.answer == "" {
				return nil
			}
			return strings.NewReader(test.answer)
		}
		isRoot, uninstallEnvFor = func() bool { return true }, func() uninstallEnv { return newEnv(&removed, test.removeErr) }
		var out strings.Builder
		err := run(t.Context(), append([]string{"uninstall"}, test.args...), &out)
		if (test.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), test.wantErr)) || removed != test.wantRemoved || !strings.Contains(out.String(), test.wantOutput) {
			t.Errorf("%s: err %v removed %d output %q", name, err, removed, out.String())
		}
	}
	// Without root the command re-runs itself under sudo with its arguments and removes nothing itself.
	var elevatedArgs []string
	defer func(e func(context.Context, []string, io.Writer) error) { elevate = e }(elevate)
	elevate = func(_ context.Context, args []string, _ io.Writer) error { elevatedArgs = args; return nil }
	isRoot = func() bool { return false }
	uninstallEnvFor = func() uninstallEnv { t.Fatal("a non-root run touched the host"); return uninstallEnv{} }
	if err := run(t.Context(), []string{"uninstall", "--remove-data", "--yes"}, io.Discard); err != nil || strings.Join(elevatedArgs, " ") != "uninstall --remove-data --yes" {
		t.Fatalf("err %v re-exec args %q", err, elevatedArgs)
	}
	// The default wiring points at the real host paths and the real elevation, with nothing missing.
	env := defaultUninstallEnv()
	if env.systemctl == nil || env.run == nil || env.teardown == nil || env.removeLogs == nil || env.removeLocal == nil || env.removeManuals == nil || env.unitDir != systemUnitDir ||
		env.runtimeDir != systemdRuntimeDir || env.binaries != defaultBinaries || env.binary != "/usr/local/bin/pbh" || env.paths != defaultHostPaths(defaultState) {
		t.Fatalf("default env %+v", env)
	}
}

// On a machine that runs the server, uninstall asks before stopping the
// whole Paperboat, names how to remove only the node, and without a
// terminal needs --yes. A node-only machine is never asked.
func TestUninstallAsksOnAServerMachine(t *testing.T) {
	root := t.TempDir()
	removed := 0
	f := newFakeHost(t, "60000 65535")
	defer func(r func() bool, e func() uninstallEnv, c func() io.Reader, s, si func() bool) {
		isRoot, uninstallEnvFor, confirmInput, serverHere, serverInstalledHere = r, e, c, s, si
	}(isRoot, uninstallEnvFor, confirmInput, serverHere, serverInstalledHere)
	serverInstalledHere = func() bool { return true }
	isRoot = func() bool { return true }
	uninstallEnvFor = func() uninstallEnv {
		return uninstallEnv{
			systemctl: func(context.Context, string, ...string) (string, error) { return "", nil }, run: f.run,
			unitDir: filepath.Join(root, "units"), runtimeDir: filepath.Join(root, "no-systemd"), paths: f.paths,
			binaries: filepath.Join(root, "lib"), binary: filepath.Join(root, "pbh"),
			teardown: func(context.Context) error { return nil }, removeLocal: func() error { removed++; return nil },
			removeLogs: func(context.Context, io.Writer) error { return nil },
		}
	}
	const question = "This machine runs your Paperboat server, not only a node. Uninstalling stops it for everyone. Continue?"
	const way = "take node out of PAPERBOAT_PARTS in /etc/paperboat/paperboat.env and run pbh apply"

	// Told no on a terminal: the question and the way out are printed, nothing is removed.
	serverHere = func() bool { return true }
	confirmInput = func() io.Reader { return strings.NewReader("\n") }
	var out strings.Builder
	if err := uninstall(t.Context(), false, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), question) || !strings.Contains(out.String(), way) || !strings.Contains(out.String(), "Nothing changed.") {
		t.Fatalf("refusal: %q", out.String())
	}

	// Without a terminal it needs --yes, and says the same way out.
	confirmInput = func() io.Reader { return nil }
	out.Reset()
	if err := uninstall(t.Context(), false, false, &out); err == nil || !strings.Contains(err.Error(), "--yes") || !strings.Contains(err.Error(), way) {
		t.Fatalf("no terminal: %v", err)
	}

	// Told yes: the uninstall runs, keeping the local data.
	confirmInput = func() io.Reader { return strings.NewReader("y\n") }
	out.Reset()
	if err := uninstall(t.Context(), false, false, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), question) || !strings.Contains(out.String(), "retained for reinstall") {
		t.Fatalf("told yes: %q", out.String())
	}

	// --yes answers without a terminal, with no question.
	confirmInput = func() io.Reader { return nil }
	out.Reset()
	if err := uninstall(t.Context(), false, true, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), question) {
		t.Fatalf("--yes still asked: %q", out.String())
	}

	// A machine with only a node is never asked.
	serverHere = func() bool { return false }
	out.Reset()
	if err := uninstall(t.Context(), false, false, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), question) || !strings.Contains(out.String(), "retained for reinstall") {
		t.Fatalf("node-only machine: %q", out.String())
	}
}
