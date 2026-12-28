package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
)

// fakeInstall (per OS) lays out Base() and user\ for the login user "alice" and makes this process alice (self) or
// another, non-privileged account; it runs the same as root, a normal user or an elevated Windows token.

func gateRefusal(err error) string {
	var usage usageError
	if errors.As(err, &usage) {
		return usage.publicMessage
	}
	return ""
}

func gate(args ...string) error { return enforceOperatorGate(args) }

// The hidden entry points the service manager, paperboatd and sshd start (as root/SYSTEM, the login user or sshd's
// account) pass the gate untouched; each must resolve to itself, not to `pb daemon` with arguments.
func TestOperatorGateNeverAppliesToServiceCommandLines(t *testing.T) {
	root := newRootCommand()
	for _, args := range [][]string{
		{"daemon", "__host"}, {"daemon", "__sessions"}, {"daemon", "__userdir"},
		{"daemon", "__runtime-bootstrap"}, {"daemon", "__query-console-mode"}, {"daemon", "__windows-sshd-service"},
		{"__runtime-service"}, {"__ssh-proxy"}, {gitSSHCommand}, {"__ssh-certificate"}, {"__tray-feed"}, {"__push-held-files"}, {"__join-version"},
	} {
		command, _, err := root.Find(args)
		if err != nil || command.Name() != args[len(args)-1] {
			t.Fatalf("%v resolves to %v (err %v)", args, command, err)
		}
		if operatorGateApplies(command) {
			t.Fatalf("%v is gated", args)
		}
	}
	// `pb daemon` itself is gated: the service manager starts it as root/SYSTEM, which the gate admits.
	for _, args := range [][]string{{"status"}, {"login"}, {"service", "publish"}, {"env", "hook"}, {"daemon"}, {"daemon", "start"}} {
		if command, _, err := root.Find(args); err != nil || !operatorGateApplies(command) {
			t.Fatalf("%v not gated (err %v)", args, err)
		}
	}
}

func TestOperatorGateRefusesOtherAccountBeforeRunning(t *testing.T) {
	fakeInstall(t, false)
	want := adminclient.OtherAccountMessage("alice")
	for _, args := range [][]string{
		{"status"}, {"login"}, {"setup"}, {"pair"}, {"service", "publish"}, {"install"}, {"daemon"}, {"daemon", "start"},
		{"login", "--config", filepath.Join(t.TempDir(), "bob.json")}, // another profile is still another account
	} {
		if got := gateRefusal(gate(args...)); got != want {
			t.Fatalf("%v: refusal %q, want %q", args, got, want)
		}
	}
}

func TestOperatorGatePassesOperatorAndExemptCommands(t *testing.T) {
	fakeInstall(t, true)
	for _, args := range [][]string{{"status"}, {"pair"}, {"login"}, {"install"}, {}} {
		if err := gate(args...); err != nil {
			t.Fatalf("login user %v: %v", args, err)
		}
	}
	fakeInstall(t, false)
	for _, args := range [][]string{
		{"version"}, {"doctor"}, {"uninstall"}, {"update"}, {"completion", "bash"}, {"help"}, {"help", "status"},
		{"status", "--help"}, {"--version"}, {"--json", "--version"}, {"daemon", "__host"},
	} {
		if err := gate(args...); err != nil {
			t.Fatalf("exempt %v: %v", args, err)
		}
	}
	privileged = func() bool { return true } // fakeInstall restores it
	if err := gate("status"); err != nil {
		t.Fatalf("administrator: %v", err)
	}
}

func TestOperatorGateNoInstallNoGate(t *testing.T) {
	fakeInstall(t, false)
	missing := filepath.Join(t.TempDir(), "missing")
	operatorSystemBase = func() string { return missing } // fakeInstall restores it
	for _, args := range [][]string{{"status"}, {"login"}, {"install"}, {"daemon"}} {
		if err := gate(args...); err != nil {
			t.Fatalf("%v with no install: %v", args, err)
		}
	}
}

// Installed and not yet paired, user\ is empty: the login user pairs and reinstalls, another account is refused;
// after pb uninstall (Base() gone) any account's install is a first install.
func TestOperatorGateInstallLifecycle(t *testing.T) {
	fakeInstall(t, true)
	for _, args := range [][]string{{"pair"}, {"install"}, {"reset"}} {
		if err := gate(args...); err != nil {
			t.Fatalf("login user %v: %v", args, err)
		}
	}
	base := fakeInstall(t, false)
	if gateRefusal(gate("install")) == "" {
		t.Fatal("another account's install over an existing install ran")
	}
	if err := os.RemoveAll(base); err != nil {
		t.Fatal(err)
	}
	if err := gate("install"); err != nil {
		t.Fatalf("first install after uninstall: %v", err)
	}
}

// The gate runs from main for every command, so no command's own pre-run can skip it.
func TestEarlyOperatorGateCoversEveryVisibleCommand(t *testing.T) {
	exempt := map[string]bool{"version": true, "help": true, "doctor": true, "completion": true,
		"install": true, "uninstall": true, "update": true}
	if !maps.Equal(operatorGateExempt, exempt) {
		t.Fatalf("exempt commands changed: %v", operatorGateExempt)
	}
	fakeInstall(t, false)
	want := adminclient.OtherAccountMessage("alice")
	count := 0
	var walk func(command *cobra.Command, path []string)
	walk = func(command *cobra.Command, path []string) {
		for _, child := range command.Commands() {
			if !operatorGateApplies(child) {
				continue
			}
			next := append(append([]string{}, path...), child.Name())
			count++
			if got := gateRefusal(gate(next...)); got != want {
				t.Errorf("%v: refusal %q", next, got)
			}
			walk(child, next)
		}
	}
	walk(newRootCommand(), nil)
	if count < 20 {
		t.Fatalf("only %d commands gated", count)
	}
	for _, args := range [][]string{{"env", "hook", "--emit", "sh"}, {"--json"}} {
		if gateRefusal(gate(args...)) != want {
			t.Fatalf("%v not gated", args)
		}
	}
}

func TestOperatorGateRefusalOutput(t *testing.T) {
	refusal := localArgumentError(adminclient.OtherAccountMessage(`PC\alice`))
	var stdout, stderr bytes.Buffer
	if code := reportLoginUserFailure([]string{"status", "--json"}, refusal, &stdout, &stderr); code == 0 {
		t.Fatal("exit 0")
	}
	var receipt struct {
		OK    bool `json:"ok"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &receipt); err != nil || receipt.OK || receipt.Error.Message != adminclient.OtherAccountMessage(`PC\alice`) {
		t.Fatalf("json receipt %q err %v", stdout.String(), err)
	}
	stdout.Reset()
	code := reportLoginUserFailure([]string{"status"}, refusal, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), adminclient.OtherAccountMessage(`PC\alice`)) || stdout.Len() != 0 {
		t.Fatalf("text: stdout %q stderr %q", stdout.String(), stderr.String())
	}
}

// assertFailsClosed: an install whose login user cannot be proven refuses its own login user's gated commands
// with the way out, while the exempt commands that repair or remove it, and administrators, still run.
func assertFailsClosed(t *testing.T, name string) {
	t.Helper()
	if got := gateRefusal(gate("status")); !strings.Contains(got, "pb uninstall") {
		t.Fatalf("%s: status admitted (refusal %q)", name, got)
	}
	for _, args := range [][]string{{"doctor"}, {"uninstall"}, {"install"}, {"update"}} {
		if err := gate(args...); err != nil {
			t.Fatalf("%s: %v refused: %v", name, args, err)
		}
	}
	old := privileged
	defer func() { privileged = old }()
	privileged = func() bool { return true }
	if err := gate("status"); err != nil {
		t.Fatalf("%s: administrator refused: %v", name, err)
	}
}
