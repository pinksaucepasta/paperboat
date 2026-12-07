//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// A non-administrator's `pb install` of the installed version, and another account's on this computer, create no
// file: an install.lock in that user's state directory was left behind (e2e).
func TestNoOpAndForeignInstallsWriteNothing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root repairs the command link")
	}
	home, commands := shorttemp.Dir(t), t.TempDir() // the local API socket under HOME has a length limit
	t.Setenv("HOME", home)
	for _, key := range []string{"XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "PAPERBOAT_RUNTIME_STATE_ROOT", config.EnvConfigPath} {
		t.Setenv(key, "")
	}
	executable := filepath.Join(t.TempDir(), "pb")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self) // a native binary of this platform
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, image, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := installsource.Inspect(executable, "1.2.3", installsource.Custom)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := service.DefaultLayout(runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(layout.Binary, filepath.Join(commands, "pb")); err != nil {
		t.Fatal(err)
	}
	directory, owner, declared := systemCommandDirectory, installedRuntimeOwner, declaredDaemonServer
	t.Cleanup(func() {
		systemCommandDirectory, installedRuntimeOwner, declaredDaemonServer = directory, owner, declared
	})
	systemCommandDirectory = commands
	declaredDaemonServer = func(string) (string, error) { return "", nil }
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return true })
	written := func() (paths []string) {
		_ = filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && !entry.IsDir() {
				paths = append(paths, path)
			}
			return nil
		})
		return paths
	}

	installedRuntimeOwner = func() (int, bool) { return os.Getuid(), true }
	command, err := installUpdateSource(ctx, executable, source, "", false, false, "")
	if err != nil || command != filepath.Join(commands, "pb") {
		t.Fatalf("no-op install: %q %v", command, err)
	}
	if files := written(); len(files) != 0 {
		t.Fatalf("no-op install wrote %v", files)
	}

	installedRuntimeOwner = func() (int, bool) { return os.Getuid() + 1, true }
	if _, err := installUpdateSource(ctx, executable, source, "", false, false, ""); err == nil || !strings.Contains(err.Error(), "set up for the account") {
		t.Fatalf("another account's install: %v", err)
	}
	if files := written(); len(files) != 0 {
		t.Fatalf("a refused install wrote %v", files)
	}
}
