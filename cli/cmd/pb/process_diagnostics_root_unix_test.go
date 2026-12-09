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
)

// A root pb process (paperboatd, `sudo pb install`) keeps its diagnostics in root/, never under user/: a root-made
// user/runtime/daemon/diagnostics left the login user unable to create its own state (fresh install 11/11 red).
func TestRootProcessDiagnosticsStayOutOfUserDir(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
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

// Before `pb install` (no root/), every command keeps its diagnostics in memory: nothing is created in the state
// directory and no "could not be saved" warning is printed (it was, on every command of a fresh machine).
func TestDiagnosticsStayInMemoryBeforeInstall(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(t.TempDir(), "state"), t.TempDir()))
	var stderr bytes.Buffer
	_, closeDiagnostics := openProcessDiagnostics(context.Background(), []string{"--no-customization", "version"}, &errorreport.Reporter{}, &stderr)
	closeDiagnostics()
	if _, err := os.Lstat(statedir.Base()); !os.IsNotExist(err) {
		t.Fatalf("a command created the state directory before install: %v", err)
	}
	if strings.Contains(stderr.String(), "could not be saved") {
		t.Fatalf("warning before install: %s", stderr.String())
	}
}
