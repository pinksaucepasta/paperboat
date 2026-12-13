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

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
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

// Restored from main's service_command_test.go. `pb daemon run` now delegates to paperboatd
// (TestRunCommandRunsPaperboatd), so the startup-failure behaviour it once proved end-to-end is
// asserted at its surviving subject: loadDaemonConfig (main.go:583), reached via the host child
// (main.go:265). It must keep the typed *json.SyntaxError cause and not leak the config path.
func TestRunCommandDelegatesToLocalDaemonAndPreservesStartupFailure(t *testing.T) {
	invalid := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalid, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	command := NewCommand()
	command.SetOut(&bytes.Buffer{})
	command.SetErr(&bytes.Buffer{})
	if err := command.ParseFlags([]string{"--config", invalid, "--server", "https://api.example.test"}); err != nil {
		t.Fatal(err)
	}
	_, err := loadDaemonConfig(command)
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) || strings.Contains(err.Error(), invalid) {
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

// Restored from 5de27f71b6 daemoncmd/owner_presence_test.go TestServiceStatusSaysStoppedByOwner (lost in the L9
// rewrite, report §4 T1): a machine its owner took offline (paperboatd answers Online=false) reports
// status="stopped" with stopped_by_owner=true and the OwnerStoppedStatus sentence, so scripts and owners can tell
// "stopped by its owner" from "not running" and "degraded".
func TestServiceStatusSaysStoppedByOwner(t *testing.T) {
	previous := adminCall
	t.Cleanup(func() { adminCall = previous })
	statusJSON, err := json.Marshal(adminapi.Status{Online: false})
	if err != nil {
		t.Fatal(err)
	}
	adminCall = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		return adminapi.Response{OK: true, Result: statusJSON}, nil
	}
	command := serviceCommand()
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(new(bytes.Buffer))
	command.SetArgs([]string{"status", "--json"})
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &envelope); err != nil {
		t.Fatalf("%q: %v", stdout.String(), err)
	}
	result := envelope.Data
	message, _ := result["message"].(string)
	if result["status"] != "stopped" || result["stopped_by_owner"] != true || result["online"] != false ||
		!strings.Contains(message, OwnerStoppedStatus) {
		t.Fatalf("status = %v, want status=stopped stopped_by_owner=true message containing %q", result, OwnerStoppedStatus)
	}
}

// pb service status for a service that does not answer names the command that starts it: pb service start, or pb
// daemon start without systemd (6822acec7a). Before, it said only "not running".
func TestServiceStatusNotRunningNamesTheStartCommand(t *testing.T) {
	command := ServiceCommand()
	var stdout bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(new(bytes.Buffer))
	command.SetArgs([]string{"status"})
	if err := command.ExecuteContext(t.Context()); err != nil || !strings.Contains(stdout.String(), "not-running") ||
		!strings.Contains(stdout.String(), "`"+adminclient.StartCommand()+"`") {
		t.Fatalf("err=%v stdout=%q", err, stdout.String())
	}
}
