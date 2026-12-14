//go:build windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
