//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// privilegedStepFixture is what installService needs to reach its privileged step: an owner-only copy of the test
// binary as the supplied pb, a fresh state directory and a server address (a test build has no default server).
// The install takes the sudo path also when the test runs as root (CI): runningAsRoot is the seam.
func privilegedStepFixture(t *testing.T) (executable string, source installsource.Source, server string) {
	t.Helper()
	previousRoot := runningAsRoot
	t.Cleanup(func() { runningAsRoot = previousRoot })
	runningAsRoot = func() bool { return false }
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv("TERM", "dumb") // a plain step: no sudo probe on the developer's terminal
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(home, "base"), filepath.Join(home, "run")))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	executable = filepath.Join(home, "pb")
	if err := os.WriteFile(executable, data, 0o700); err != nil {
		t.Fatal(err)
	}
	source, err = installsource.Inspect(executable, "dev-test", installsource.Custom)
	if err != nil {
		t.Fatal(err)
	}
	return executable, source, "https://control.example.test"
}

// fakePrivilegedStep makes the privileged install step the shell script, run with the request on its stdin.
func fakePrivilegedStep(t *testing.T, script string) {
	t.Helper()
	previous := privilegedInstallCommand
	t.Cleanup(func() { privilegedInstallCommand = previous })
	privilegedInstallCommand = func(ctx context.Context, _ int, _, _, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", script)
	}
}

// boundPrivilegedStep sets the privileged step's outer bound for one test.
func boundPrivilegedStep(t *testing.T, bound time.Duration) {
	t.Helper()
	previous := suppliedInstallBound
	t.Cleanup(func() { suppliedInstallBound = previous })
	suppliedInstallBound = bound
}
