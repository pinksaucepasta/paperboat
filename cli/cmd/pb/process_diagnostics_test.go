package main

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

func TestTeardownDiagnosticsDoesNotOpenRemovedStorage(t *testing.T) {
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{}, errors.New("removed storage") }
	})
	for _, args := range [][]string{
		{"uninstall", "--json"},
		{"--no-customization", "uninstall", "--json"},
		{"--config", "private-config", "reset", "--json"},
		{"__runtime-service", "purge"},
		{"__runtime-service", "purge", "--preserve-cli"},
		// The root host service's unit: HOME is root's, where its segment outlived every uninstall.
		{"daemon", "__runtime-host-service", "--uid", "1000", "--gid", "1000", "--listen-address", "127.0.0.1:1"},
	} {
		t.Run(args[0]+args[1], func(t *testing.T) {
			var stderr bytes.Buffer
			_, closeDiagnostics := openProcessDiagnostics(ctx, args, &errorreport.Reporter{}, &stderr)
			closeDiagnostics()
			if stderr.Len() != 0 {
				t.Fatalf("teardown accessed diagnostic storage: %s", stderr.String())
			}
		})
	}
}

func TestForegroundSupervisorKeepsItsDiagnosticsOnTheStateVolume(t *testing.T) {
	want := hostruntimecmd.ForegroundDiagnosticsDirectory()
	if want == "" {
		t.Skip("the container supervisor is Linux only")
	}
	// The command is found from the real arguments, before its flags are parsed.
	args := []string{"daemon", "--foreground"}
	command, _, err := newRootCommand().Find(args)
	if err != nil {
		t.Fatal(err)
	}
	if got := foregroundDiagnosticsDirectory(command, args); got != want {
		t.Fatalf("foreground diagnostics directory = %q; want %q (root's home is read-only in the image)", got, want)
	}
	if got := foregroundDiagnosticsDirectory(command, []string{"daemon"}); got != "" {
		t.Fatalf("a daemon without --foreground uses %q", got)
	}
}

// PB-U1: a step pb re-runs as root through sudo (here the macOS man-pages step) wrote diagnostics under root's home.
func TestElevatedStepsWriteNoDiagnosticsUnderRootsHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo re-runs are Unix only")
	}
	rootState := t.TempDir()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.euid = func() int { return 0 }
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{StateRoot: rootState}, nil }
	})
	run := func(t *testing.T) []os.DirEntry {
		var stderr bytes.Buffer
		_, closeDiagnostics := openProcessDiagnostics(ctx, []string{"--no-customization", "__man-pages", "--directory", t.TempDir()}, &errorreport.Reporter{}, &stderr)
		closeDiagnostics()
		entries, _ := os.ReadDir(rootState)
		return entries
	}
	t.Setenv("PAPERBOAT_INVOKING_UID", "1000")
	if entries := run(t); len(entries) != 0 {
		t.Fatalf("elevated step wrote under root's state: %v", entries)
	}
	// An admin's own `sudo pb ...` is not a Paperboat re-run: it keeps its diagnostics on disk.
	os.Unsetenv("PAPERBOAT_INVOKING_UID")
	t.Setenv("SUDO_UID", "1000")
	if entries := run(t); len(entries) == 0 {
		t.Fatal("an admin's own sudo run lost its disk diagnostics")
	}
}
