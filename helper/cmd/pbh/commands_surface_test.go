package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/shared/edgeports"
	"github.com/spf13/cobra"
)

// The Cobra conversion must not move a single command or flag: every name
// and default below is what the stdlib flag sets defined, and callers
// (unit files, cron, the install line, systemd-run units) spell them so.
func TestCommandSurfacePreserved(t *testing.T) {
	root := newRootCommand(nil)
	root.InitDefaultHelpCmd()
	root.InitDefaultCompletionCmd()
	want := map[string]map[string]string{
		"pbh":                 {"debug": "false", "no-telemetry": "false"},
		"pbh setup":           {"proxy-file": ""},
		"pbh install":         {"endpoint-host": "", "claim-listen": fmt.Sprintf("[::]:%d", edgeports.Claim), "control-ca": "", "sentry-dsn": "", "remove-sentry-dsn": "false", "api": "", "join-file": "", "proxy-file": "", "state-dir": defaultState, "no-service": "false", "relay-image": "", "edge-image": ""},
		"pbh apply":           {"check": "false", "tls": "", "hold": "", "steps": "", "force": "false", "short-stop": "false", "schema-skew-ok": "false", "state-dir": defaultState, "no-service": "false", "unattended": "false", "restoring": "false", "server-image": "", "proxy-image": "", "console-image": "", "admin-image": "", "relay-image": "", "edge-image": ""},
		"pbh restore":         {"to": "", "from": "", "recovery-key-file": "", "yes": "false", "undo": "false", "tls": ""},
		"pbh admin link":      {"email": "", "reset-second-factor": "false", "state-dir": defaultState},
		"pbh admin machine":   {"state-dir": defaultState},
		"pbh check-host":      {"api": "", "join-file": "", "proxy-file": "", "control-ca": ""},
		"pbh serve":           {"state-dir": defaultState},
		"pbh status":          {},
		"pbh doctor":          {"state-dir": defaultState},
		"pbh uninstall":       {"remove-data": "false", "yes": "false"},
		"pbh maintenance":     {"text": "", "until": "", "state-dir": defaultState},
		"pbh logs":            {"follow": "false", "since": "0s", "lines": "200", "state-dir": defaultState},
		"pbh journal":         {},
		"pbh restart":         {"state-dir": defaultState},
		"pbh update":          {"state-dir": defaultState, "yes": "false", "to": "", "abort": "false", "hold": "", "steps": "", "force": "false", "short-stop": "false", "schema-skew-ok": "false"},
		"pbh update-apply":    {"state-dir": defaultState, "request": "", "to": ""},
		"pbh update-task":     {"state-dir": defaultState, "id": "", "kind": "", "to": "", "short-stop": "false"},
		"pbh update-settle":   {"state-dir": defaultState},
		"pbh database":        {},
		"pbh version":         {},
		"pbh admin":           {},
		"pbh completion bash": {},
	}
	for path, flags := range want {
		command, _, err := root.Find(strings.Fields(path)[1:])
		if err != nil || command == nil || command.CommandPath() != path {
			t.Errorf("%s: not found (%v)", path, err)
			continue
		}
		for name, def := range flags {
			f := command.Flags().Lookup(name)
			if f == nil {
				f = command.PersistentFlags().Lookup(name)
			}
			if f == nil {
				t.Errorf("%s: no flag --%s", path, name)
			} else if f.DefValue != def {
				t.Errorf("%s: --%s default %q, want %q", path, name, f.DefValue, def)
			}
		}
	}
	for _, hidden := range []string{"database", "update-task", "update-settle"} {
		child := findChild(root, hidden)
		if child == nil || !child.Hidden {
			t.Errorf("%s is not a hidden command", hidden)
		}
	}
	for _, visible := range []string{"setup", "install", "apply", "restore", "admin", "check-host", "serve", "status", "logs", "journal", "restart", "update", "update-apply", "maintenance", "doctor", "uninstall", "version"} {
		child := findChild(root, visible)
		if child == nil || child.Hidden {
			t.Errorf("%s should be a visible command", visible)
		}
		if child.HasParent() && child.Parent() == root && child.GroupID == "" {
			t.Errorf("%s has no help group", visible)
		}
	}
}

func findChild(parent *cobra.Command, name string) *cobra.Command {
	for _, child := range parent.Commands() {
		if child.Name() == name {
			return child
		}
	}
	return nil
}
