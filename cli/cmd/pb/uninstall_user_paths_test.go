package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"

	"github.com/spf13/cobra"
)

// a Mac test VM 2026-11-13: pb uninstall left ~/Library/Logs/Paperboat (the per-user daemon's log) behind.
func TestUninstallRemovesTheDaemonLogFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // Windows: os.UserHomeDir reads USERPROFILE
	command := &cobra.Command{}
	command.Flags().String("config", "", "")
	command.Flags().String("state-root", "", "")
	paths, err := userPaperboatRemovalPaths(command)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, "Library", "Logs", "Paperboat")
	for _, path := range paths {
		if path == want {
			return
		}
	}
	t.Fatalf("%s is not removed on uninstall: %v", want, paths)
}

// PB-U1 on dev-0a637d078: pb uninstall left $XDG_RUNTIME_DIR/paperboat (managed-SSH known_hosts) behind. The local
// API now lives below statedir (state in RuntimeDir()/daemon, the socket at WorkSocket() in RunDir()), which root's
// uninstall removes as fixed paths (hostinstall.Uninstall); nothing of it is in XDG_RUNTIME_DIR any more. Resolving
// what to delete must not create the roots it then deletes.
func TestUninstallRemovesTheDaemonRuntimeRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses named pipes: no socket directory")
	}
	home, runtimeDir := shorttemp.Dir(t), shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")
	t.Setenv(localtestroot.EnvName, home)
	command := &cobra.Command{}
	command.Flags().String("config", "", "")
	command.Flags().String("state-root", "", "")
	daemonState := filepath.Join(statedir.RuntimeDir(), "daemon")
	paths, err := userPaperboatRemovalPaths(command)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(daemonState); !os.IsNotExist(err) || slices.Contains(paths, daemonState) {
		t.Fatalf("resolving removal paths created or listed a missing local API root: %v %v", err, paths)
	}
	if entries, _ := os.ReadDir(runtimeDir); len(entries) != 0 {
		t.Fatalf("resolving removal paths wrote to XDG_RUNTIME_DIR: %v", entries)
	}
	located, err := localapi.CurrentPaths(os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	// The login user's local API creates its state root; root never creates inside user/, so as root the test makes it.
	if err := os.MkdirAll(located.StateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{located.StateRoot, located.SocketPath} {
		if !strings.HasPrefix(path, statedir.Base()+string(filepath.Separator)) && !strings.HasPrefix(path, statedir.RunDir()+string(filepath.Separator)) {
			t.Fatalf("the local API keeps %s outside statedir, which uninstall would leave behind", path)
		}
	}
	if paths, err = userPaperboatRemovalPaths(command); err != nil || !slices.Contains(paths, daemonState) {
		t.Fatalf("%s is not removed on uninstall: %v %v", daemonState, paths, err)
	}
}

// PB-U1 on dev-0a637d078: removal commands keep diagnostics in memory; services keep them on disk.
func TestRemovalCommandsKeepDiagnosticsInMemory(t *testing.T) {
	runtimeService := &cobra.Command{Use: "__runtime-service"}
	cases := []struct {
		name    string
		command *cobra.Command
		args    []string
		goos    string
		want    bool
	}{
		{"purge", runtimeService, []string{"__runtime-service", "purge"}, "linux", true},
		{"purge only as an argument", runtimeService, []string{"__runtime-service", "hostd", "purge"}, "linux", false},
		{"Windows elevated helper", runtimeService, []string{"__runtime-service", "bridge", "--request", "r"}, "windows", true},
		{"service process", runtimeService, []string{"__runtime-service", "hostd"}, "linux", false},
		{"uninstall", &cobra.Command{Use: "uninstall"}, nil, "linux", true},
		{"complete-uninstall off Windows", &cobra.Command{Use: "__complete-uninstall"}, nil, "linux", false},
		{"complete-uninstall on Windows", &cobra.Command{Use: "__complete-uninstall"}, nil, "windows", true},
		{"status", &cobra.Command{Use: "status"}, nil, "linux", false},
	}
	for _, tc := range cases {
		if got := diagnosticsStayInMemory(tc.command, tc.args, tc.goos); got != tc.want {
			t.Errorf("%s: diagnosticsStayInMemory = %v, want %v", tc.name, got, tc.want)
		}
	}
}
