//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// B4 (L6 e2e plan): pb install / pb update --from of the build that already runs and is healthy changes nothing:
// no privileged step, no restart.
func TestInstallOfTheRunningBuildStartsNoPrivilegedStep(t *testing.T) {
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(home, "base"), filepath.Join(home, "run")))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(home, "pb")
	if err := os.WriteFile(executable, data, 0o700); err != nil {
		t.Fatal(err)
	}
	source, err := installsource.Inspect(executable, "dev-test", installsource.Custom)
	if err != nil {
		t.Fatal(err)
	}
	server := "https://control.example.test" // a test build has no default server
	started := false
	previous := privilegedInstallCommand
	privilegedInstallCommand = func(ctx context.Context, _ int, _, _ string, _ string, _ ...string) *exec.Cmd {
		started = true
		return exec.CommandContext(ctx, "/bin/false")
	}
	t.Cleanup(func() { privilegedInstallCommand = previous })
	if os.Geteuid() == 0 {
		t.Skip("as root a not-current install would run the real installer")
	}
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return true })
	if _, err := installUpdateSource(ctx, executable, source, "", false, false, server); err != nil || started {
		t.Fatalf("an install of the running build started the privileged step (started %v, err %v)", started, err)
	}
	ctx = WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return false })
	if _, _ = installUpdateSource(ctx, executable, source, "", false, false, server); !started {
		t.Fatal("an install of another build did not reach the privileged step")
	}
}
