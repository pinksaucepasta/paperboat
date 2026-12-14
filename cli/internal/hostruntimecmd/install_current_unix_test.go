//go:build darwin || linux

package hostruntimecmd

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
	"github.com/pinksaucepasta/paperboat/cli/internal/shorttemp"
)

// B4 (L6 e2e plan): pb install / pb update --from of the build that already runs and is healthy changes nothing:
// no privileged step, no restart.
func TestInstallOfTheRunningBuildStartsNoPrivilegedStep(t *testing.T) {
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv(localtestroot.EnvName, home)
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
	if _, err := installService(ctx, executable, source, ""); err != nil || started {
		t.Fatalf("an install of the running build started the privileged step (started %v, err %v)", started, err)
	}
	ctx = WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return false })
	if _, _ = installService(ctx, executable, source, server); !started {
		t.Fatal("an install of another build did not reach the privileged step")
	}
}

// F1-07: a non-admin `pb install` fails in the privileged step. The failure is the only thing the user is told: its
// authored step and recovery action, never the private reason the step printed (the privileged inventory that
// followed it, and could bury it under "could not finish the command", is gone).
func TestFailedPrivilegedInstallKeepsTheAuthoredMessageAndHidesTheReason(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root the install runs in process, with no privileged step to fail")
	}
	home := shorttemp.Dir(t)
	t.Setenv("HOME", home)
	t.Setenv(localtestroot.EnvName, home)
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
	previous := privilegedInstallCommand
	privilegedInstallCommand = func(ctx context.Context, _ int, _, _ string, _ string, _ ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo PRIVATE-REASON >&2; echo 'pb: cause: install Paperboat machine guard' >&2; exit 1")
	}
	t.Cleanup(func() { privilegedInstallCommand = previous })
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return false })
	_, failure := installService(ctx, executable, source, "https://control.example.test")
	if failure == nil {
		t.Fatal("a failed privileged install reported success")
	}
	message := failure.Error()
	for _, phrase := range []string{"installing the Paperboat service failed", "administrator access", "pb install"} {
		if !strings.Contains(message, phrase) {
			t.Fatalf("the failure lost %q: %q", phrase, message)
		}
	}
	if strings.Contains(message, "PRIVATE-REASON") {
		t.Fatalf("the failure shows the private reason: %q", message)
	}
	// a pb install --json reader sees only stdout: the step the child named rides in the error as failed_step.
	var stepped interface{ FailedStep() string }
	if !errors.As(failure, &stepped) || stepped.FailedStep() != "install Paperboat machine guard" {
		t.Fatalf("the failure lost the step the privileged child named: %#v", failure)
	}
}

func TestPrivilegedFailedStepPrefersTheCauseLine(t *testing.T) {
	for stderr, want := range map[string]string{
		"pb: installing failed\npb: cause: write unit\nsudo: done\n": "write unit",
		"noise\npb: first\npb: Paperboat installation failed\n":      "Paperboat installation failed",
		"PRIVATE-REASON\n": "",
	} {
		if got := privilegedFailedStep(stderr); got != want {
			t.Fatalf("privilegedFailedStep(%q) = %q, want %q", stderr, got, want)
		}
	}
}

// update-matrix P1 second_upgrade_noop (stack-1, 2026-12-14): `pb install --server S` run again by the login user
// reinstalled, because the installed server came from root's install.json, which that user cannot read. It comes
// from paperboatd's status now.
func TestAlreadyCurrentWithAnInstallRecordTheCallerCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads any file")
	}
	base := shorttemp.Dir(t)
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(base, "run")))
	if err := os.MkdirAll(statedir.RootDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.InstallFile(), []byte(`{"control_url":"https://self.example.test"}`), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(statedir.InstallFile()); err == nil {
		t.Fatal("fixture: the install record is readable")
	}
	serviceAnswers(t, "https://self.example.test", nil)
	ctx := WithCurrentCheck(context.Background(), func(context.Context, installsource.Source) bool { return true })
	if !alreadyCurrent(ctx, installsource.Source{}, "https://self.example.test") {
		t.Fatal("the running build with the installation's server is not current for a caller that cannot read install.json")
	}
}
