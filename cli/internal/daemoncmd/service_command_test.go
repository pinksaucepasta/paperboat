package daemoncmd

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestServiceCommandRegistration(t *testing.T) {
	root := NewCommand()
	for _, command := range root.Commands() {
		if command.Name() == "service" {
			t.Fatal("duplicate daemon service command remains registered")
		}
	}

	runCmd, _, err := root.Find([]string{"run"})
	if err != nil || runCmd == nil || runCmd.Name() != "run" {
		t.Fatalf("expected 'run' command to be registered: %v", err)
	}

	var buf bytes.Buffer
	service := ServiceCommand()
	for _, sub := range []string{"start", "stop", "restart", "status"} {
		cmd, _, err := service.Find([]string{sub})
		if err != nil || cmd == nil || cmd.Name() != sub {
			t.Fatalf("expected 'service %s' command to be registered: %v", sub, err)
		}
	}
	service.SetArgs([]string{"--help"})
	service.SetOut(&buf)
	if err := service.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("unexpected error running 'service --help': %v", err)
	}
	if !strings.Contains(buf.String(), "Take this machine online or offline") {
		t.Fatalf("expected service help text, got: %s", buf.String())
	}
}

func TestRPCCommandsRegistration(t *testing.T) {
	commands := map[string]*cobra.Command{
		"resolve": ResolveCommand(),
		"approve": ApproveCommand(),
	}
	for name, cmd := range commands {
		if cmd == nil || cmd.Name() != name && !strings.HasPrefix(cmd.Use, name) {
			t.Fatalf("expected command %s to be valid", name)
		}
	}
}

// pb daemon run is paperboatd, as pb daemon is (the local daemon runs only inside the host child), and keeps its
// exit status.
func TestRunCommandRunsPaperboatd(t *testing.T) {
	previous := paperboatdRun
	t.Cleanup(func() { paperboatdRun = previous })
	calls := 0
	paperboatdRun = func(_ context.Context, _ *cobra.Command, foreground bool) int {
		calls++
		if foreground {
			t.Error("pb daemon run asked for the foreground supervisor")
		}
		return 7
	}
	command := NewCommand()
	command.SetArgs([]string{"run"})
	var exit exitCodeError
	if err := command.ExecuteContext(t.Context()); !errors.As(err, &exit) || exit.code != 7 || calls != 1 {
		t.Fatalf("pb daemon run = %v after %d paperboatd runs", err, calls)
	}
}

func TestServiceCommandsRejectCompetingOwnerFlags(t *testing.T) {
	for _, action := range []string{"start", "stop", "restart", "status"} {
		command := serviceCommand()
		command.SetArgs([]string{action, "--service-name", "other"})
		if err := command.ExecuteContext(t.Context()); err == nil {
			t.Fatalf("%s accepted arbitrary service owner", action)
		}
	}
}
