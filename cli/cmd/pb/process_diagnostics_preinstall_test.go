package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// Before `pb install` no account's pb creates anything in the state directory: not its diagnostics, not the
// update-policy cache. A standard user's refused `pb install` created C:\ProgramData\Paperboat\user\..., and the
// administrator's install then refused the folder as another account's (golden G-06 2026-12-17, all three copies).
func TestPbCreatesNothingInTheStateDirectoryBeforeInstall(t *testing.T) {
	t.Setenv(usermode.Env, "")
	t.Setenv("PAPERBOAT_INVOKING_UID", "")
	base := t.TempDir()
	t.Cleanup(statedir.SetBaseForTest(base, t.TempDir()))
	ctx := withHostDependencies(context.Background(), func(d *hostDependencies) {
		d.daemonPaths = func() (localapi.Paths, error) {
			return localapi.Paths{StateRoot: filepath.Join(statedir.RuntimeDir(), "daemon")}, nil
		}
	})
	var stderr bytes.Buffer
	_, closeDiagnostics := openProcessDiagnostics(ctx, []string{"version"}, &errorreport.Reporter{}, &stderr)
	closeDiagnostics()
	if stderr.Len() != 0 {
		t.Fatalf("pb version before install wrote %q, want nothing", stderr.String())
	}
	if path := cliPolicyCachePath("https://api.example.test", filepath.Join(base, "config.json")); path != "" {
		t.Fatalf("update-policy cache at %s before install, want none", path)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatalf("state directory before install holds %v (%v), want nothing", entries, err)
	}
	if statedir.Privileged() {
		return // the installed side below is the login user's; root keeps no cache (B8)
	}
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if path := cliPolicyCachePath("https://api.example.test", filepath.Join(base, "config.json")); path == "" {
		t.Fatal("no update-policy cache for the login user of an installed machine")
	}
}
