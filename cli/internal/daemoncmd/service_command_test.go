package daemoncmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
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
	if !strings.Contains(buf.String(), "take this machine online or offline") || !strings.Contains(buf.String(), "These are administrator commands") {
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

func TestRunCommandDelegatesToLocalDaemonAndPreservesStartupFailure(t *testing.T) {
	command := NewCommand()
	invalid := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalid, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	command.SetArgs([]string{"run", "--config", invalid, "--server", "https://api.example.test"})
	var syntax *json.SyntaxError
	if err := command.ExecuteContext(t.Context()); !errors.As(err, &syntax) || strings.Contains(err.Error(), invalid) {
		t.Fatalf("daemon configuration error = %v", err)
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

// pb service status --json keeps a machine-readable state that install and smoke checks compare.
func TestStatusStateIsTheMachineEnum(t *testing.T) {
	for want, status := range map[string]adminapi.Status{
		"stopped":  {Online: false, HostRunning: true, HostReady: true},
		"running":  {Online: true, HostRunning: true, HostReady: true},
		"starting": {Online: true, HostRunning: true},
		"degraded": {Online: true},
	} {
		if got := StatusState(status); got != want {
			t.Fatalf("%+v: %q, want %q", status, got, want)
		}
	}
}
