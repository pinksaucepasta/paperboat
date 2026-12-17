//go:build windows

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

// An elevated pb or paperboatd (LocalSystem) keeps its diagnostics in root\, never under user\: their
// user\runtime\daemon\diagnostics left runtime\ owned by SYSTEM, so the login user's sessions owner and diagnostics
// were refused on every fresh Windows install (2026-12-14).
func TestPrivilegedWindowsDiagnosticsStayOutOfUserDir(t *testing.T) {
	if !statedir.Privileged() {
		t.Skip("needs an elevated process")
	}
	t.Setenv(usermode.Env, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	ctx := withHostDependencies(context.Background(), func(d *hostDependencies) {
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
	if err != nil || directory != filepath.Join(statedir.RootDir(), "diagnostics") || strings.HasPrefix(directory, statedir.UserDir()) {
		t.Fatalf("elevated diagnostics at %q, %v; want root\\diagnostics", directory, err)
	}
}

// The logic behind TestElevatedWindowsPbIsSilentBeforeInstall, without needing an elevated process (CI's standard
// pass is not one): a Windows system layout with no root\ is "not installed", so diagnostics stay in memory without a
// warning; with root\ it is not. It returned false on Windows, which printed the storage error of an elevated pb.
func TestNotInstalledOnWindowsWithoutRootDir(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	if !notInstalled() {
		t.Fatal("no root\\ yet, but notInstalled() is false: an elevated pb would warn on every command before install")
	}
	if _, err := os.Stat(statedir.RootDir()); !os.IsNotExist(err) {
		t.Fatalf("notInstalled() created root\\ (%v): nothing may be created before install", err)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if notInstalled() {
		t.Fatal("root\\ exists, but notInstalled() is true")
	}
}

// Before `pb install` an elevated pb (an admin shell, a GitHub runner: the release's Windows package smoke runs
// `pb --version` there) keeps its diagnostics in memory without a word: root\ does not exist yet. It printed "Local
// diagnostics could not be saved ... paperboat is not installed" on stderr, which failed the 2026.12.17.0 smoke.
func TestElevatedWindowsPbIsSilentBeforeInstall(t *testing.T) {
	if !statedir.Privileged() {
		t.Skip("needs an elevated process")
	}
	t.Setenv(usermode.Env, "")
	t.Cleanup(statedir.SetBaseForTest(t.TempDir(), t.TempDir()))
	for _, args := range [][]string{{"--version"}, {"--help"}, {"version"}} {
		var stderr bytes.Buffer
		_, closeDiagnostics := openProcessDiagnostics(context.Background(), args, &errorreport.Reporter{}, &stderr)
		closeDiagnostics()
		if stderr.Len() != 0 {
			t.Fatalf("pb %v before install wrote %q, want nothing", args, stderr.String())
		}
	}
	if _, err := os.Stat(statedir.RootDir()); !os.IsNotExist(err) {
		t.Fatalf("root\\ exists after pb before install (%v): nothing may be created before install", err)
	}
}
