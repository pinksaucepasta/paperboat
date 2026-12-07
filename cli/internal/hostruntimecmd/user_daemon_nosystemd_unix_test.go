//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
)

// A container has pb only where it was copied, never the system release binary: the no-systemd start must still
// install and start the daemon (2026.12.08.1 waited 60 s for a daemon nothing started).
func TestNoSystemdDaemonInstallerStartsDaemonWithoutSystemRelease(t *testing.T) {
	if _, err := os.Lstat(systemWorkerExecutable()); err == nil {
		t.Skip("this host has the system release binary")
	}
	original := installNoSystemdDaemon
	t.Cleanup(func() { installNoSystemdDaemon = original })
	var gotExecutable, gotConfig, gotServer string
	installNoSystemdDaemon = func(_ context.Context, executable, configPath, serverURL string) error {
		gotExecutable, gotConfig, gotServer = executable, configPath, serverURL
		return nil
	}
	path := filepath.Join(t.TempDir(), "config.json")
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerURL = "https://example.test"
	if err := noSystemdDaemonInstaller(cfg)(context.Background()); err != nil {
		t.Fatal(err)
	}
	running, _ := os.Executable()
	if gotExecutable != running || gotConfig != cfg.Path() || gotServer != "https://example.test" {
		t.Fatalf("daemon not installed from the running pb: executable %q config %q server %q", gotExecutable, gotConfig, gotServer)
	}
}
