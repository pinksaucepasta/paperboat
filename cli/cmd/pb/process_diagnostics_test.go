package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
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

// A root run keeps its diagnostics on disk, in root's own state.
func TestRootRunsKeepDiagnosticsOutOfTheUsersState(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sudo re-runs are Unix only")
	}
	// A root process keeps its disk diagnostics in root/ of the installed machine, never in the login user's state.
	t.Setenv(usermode.Env, "")
	t.Setenv(localtestroot.EnvName, t.TempDir())
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	userState := t.TempDir()
	ctx := withHostDependencies(t.Context(), func(d *hostDependencies) {
		d.euid = func() int { return 0 }
		d.daemonPaths = func() (localapi.Paths, error) { return localapi.Paths{StateRoot: userState}, nil }
	})
	t.Setenv("SUDO_UID", "1000")
	var stderr bytes.Buffer
	_, closeDiagnostics := openProcessDiagnostics(ctx, []string{"--no-customization", "__man-pages", "--directory", t.TempDir()}, &errorreport.Reporter{}, &stderr)
	closeDiagnostics()
	if entries, _ := os.ReadDir(userState); len(entries) != 0 {
		t.Fatalf("a root run wrote into the login user's state: %v", entries)
	}
	if entries, _ := os.ReadDir(filepath.Join(statedir.RootDir(), "diagnostics")); len(entries) == 0 {
		t.Fatal("a root run lost its disk diagnostics")
	}
}
