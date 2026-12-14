//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// A root pb process (paperboatd, `sudo pb install`) keeps its diagnostics in root/, never under user/: a root-made
// user/runtime/daemon/diagnostics left the login user unable to create its own state (fresh install 11/11 red).
func TestRootProcessDiagnosticsStayOutOfUserDir(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Setenv(localtestroot.EnvName, t.TempDir())
	ctx := withHostDependencies(context.Background(), func(d *hostDependencies) {
		d.euid = func() int { return 0 }
		d.daemonPaths = func() (localapi.Paths, error) {
			return localapi.Paths{StateRoot: filepath.Join(statedir.RuntimeDir(), "daemon")}, nil
		}
	})
	if directory, err := processDiagnosticsDirectory(ctx, nil); err == nil {
		t.Fatalf("diagnostics at %s before an install (want memory only)", directory)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := processDiagnosticsDirectory(ctx, nil)
	if err != nil || directory != filepath.Join(statedir.RootDir(), "diagnostics") {
		t.Fatalf("root diagnostics at %q, %v", directory, err)
	}
	if strings.HasPrefix(directory, statedir.UserDir()) {
		t.Fatalf("root diagnostics inside user/: %s", directory)
	}
}

// Before `pb install` (no root/), a login user's command cannot create the system state directory: its diagnostics
// stay in memory and no "could not be saved" warning is printed (it was, on every command of a fresh machine).
func TestDiagnosticsStayInMemoryBeforeInstall(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("checks a login user's command")
	}
	t.Setenv(usermode.Env, "")
	system := t.TempDir() // stands for /var/lib: not writable by the login user
	if err := os.Chmod(system, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(system, 0o700) })
	t.Setenv(localtestroot.EnvName, system)
	var stderr bytes.Buffer
	_, closeDiagnostics := openProcessDiagnostics(context.Background(), []string{"--no-customization", "version"}, &errorreport.Reporter{}, &stderr)
	closeDiagnostics()
	if strings.Contains(stderr.String(), "could not be saved") {
		t.Fatalf("warning before install: %s", stderr.String())
	}
}
