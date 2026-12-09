package daemoncmd

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestDaemonOwnsRuntimeEntries(t *testing.T) {
	root := NewCommand()
	for _, name := range []string{"__runtime-host", "__host", "__sessions", "__userdir", "__runtime-updated", "__runtime-activate", "__runtime-host-service", "__windows-sshd-service", "__runtime-ssh"} {
		command, _, err := root.Find([]string{name})
		if err != nil || command == root || command.Name() != name {
			t.Fatalf("missing daemon entry %s: %v", name, err)
		}
	}
	var output bytes.Buffer
	root.SetArgs([]string{"--help"})
	root.SetOut(&output)
	if err := root.ExecuteContext(context.Background()); err != nil || !strings.Contains(output.String(), "daemon") {
		t.Fatalf("help: err=%v output=%s", err, output.String())
	}
}

// The per-service runtime entries are gone: the host child and the sessions child replace them.
func TestDaemonHasNoPerServiceRuntimeEntries(t *testing.T) {
	root := NewCommand()
	for _, name := range []string{"__runtime-hostd", "__runtime-worker", "__runtime-local-daemon", "__runtime-config", "__runtime-carrier", "__runtime-session-owner"} {
		if command, _, err := root.Find([]string{name}); err == nil && command != root && command.Name() == name {
			t.Fatalf("%s is still a daemon entry", name)
		}
	}
}

func TestDaemonRejectsInvalidInvocationBeforeStartup(t *testing.T) {
	for _, args := range [][]string{{"__local-daemon"}, {"__runtime-host", "extra"}, {"run", "extra"}, {"__runtime-ssh", "--generation", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "--config", "untrusted"}, {"--unknown"}} {
		root := NewCommand()
		root.SetArgs(args)
		if err := root.ExecuteContext(context.Background()); err == nil {
			t.Fatalf("accepted invalid invocation %v", args)
		}
	}
}
