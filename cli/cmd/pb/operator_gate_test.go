package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// Every command line the installer renders for a service (systemd ExecStart, launchd ProgramArguments, Windows SCM)
// and the machine guard must pass the operator gate untouched: never refused, never re-executed.
func TestOperatorGateNeverAppliesToServiceCommandLines(t *testing.T) {
	root := newRootCommand()
	for _, args := range [][]string{
		{"daemon"},
		{"daemon", "__runtime-hostd"}, {"daemon", "__runtime-hostd", "--generation", "1"},
		{"daemon", "__runtime-host-service"}, {"daemon", "__runtime-local-daemon"},
		{"daemon", "__runtime-config"}, {"daemon", "__runtime-config", "--state-root", "/var/lib/paperboat"},
		{"daemon", "__runtime-updated"}, {"daemon", "__runtime-updated", "--restored"},
		{"daemon", "__runtime-carrier", "--generation", "1"}, {"daemon", "__runtime-session-owner", "--generation", "1"},
		{"daemon", "__windows-sshd-service"}, {"daemon", "machine-guard"},
		{"__runtime-service"}, {"__ssh-proxy"},
	} {
		command, _, err := root.Find(args)
		if err != nil {
			continue // a platform-specific entry point absent on this GOOS
		}
		if operatorGateApplies(command) {
			t.Fatalf("%v is gated", args)
		}
	}
	for _, args := range [][]string{{"status"}, {"login"}, {"service", "install"}, {"env", "hook"}} {
		if command, _, err := root.Find(args); err != nil || !operatorGateApplies(command) {
			t.Fatalf("%v not gated (err %v)", args, err)
		}
	}
}

func TestOperatorGateStaysRoot(t *testing.T) {
	root := newRootCommand()
	for _, args := range [][]string{{"service", "start"}, {"service", "stop"}, {"service", "restart"}} {
		command, _, err := root.Find(args)
		if err != nil || !operatorGateStaysRoot(command) {
			t.Fatalf("%v must stay root (err %v)", args, err)
		}
	}
	hook, _, err := root.Find([]string{"env", "hook"})
	if err != nil || operatorGateStaysRoot(hook) {
		t.Fatalf("env hook without --system must act for the operator")
	}
	if err := hook.Flags().Set("system", "true"); err != nil || !operatorGateStaysRoot(hook) {
		t.Fatalf("env hook --system must stay root (err %v)", err)
	}
	if status, _, _ := root.Find([]string{"status"}); operatorGateStaysRoot(status) {
		t.Fatal("status must act for the operator")
	}
}

func TestOperatorGateRefusalOutput(t *testing.T) {
	refusal := localArgumentError(operatorGateMessage(`PC\alice`))
	var stdout, stderr bytes.Buffer
	if code := reportOperatorGateRefusal([]string{"status", "--json"}, refusal, &stdout, &stderr); code == 0 {
		t.Fatal("exit 0")
	}
	var receipt struct {
		OK    bool `json:"ok"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &receipt); err != nil || receipt.OK || receipt.Error.Message != operatorGateMessage(`PC\alice`) {
		t.Fatalf("json receipt %q err %v", stdout.String(), err)
	}
	stdout.Reset()
	if code := reportOperatorGateRefusal([]string{"status"}, refusal, &stdout, &stderr); code == 0 || !strings.Contains(stderr.String(), operatorGateMessage(`PC\alice`)) || stdout.Len() != 0 {
		t.Fatalf("text: stdout %q stderr %q", stdout.String(), stderr.String())
	}
}
