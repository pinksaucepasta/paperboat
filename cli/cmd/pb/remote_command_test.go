package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/preferences"
)

// As in ssh, what follows the machine is the remote command's, its flags included; -- stays allowed.
func TestRemoteCommandNeedsNoDash(t *testing.T) {
	for typed, want := range map[string]string{
		"exec studio ls -la":                      "exec studio -- ls -la",
		"exec studio -- ls -la":                   "exec studio -- ls -la",
		"exec --pty studio --cwd src ls --cwd x":  "exec --pty studio --cwd src -- ls --cwd x",
		"--json exec studio --timeout=1m node -v": "--json exec studio --timeout=1m -- node -v",
		"exec studio --help":                      "exec studio --help",
		"exec studio":                             "exec studio",
		"ssh studio uname -a":                     "ssh studio -- uname -a",
		"ssh --user me studio -L 80:a:80":         "ssh --user me studio -- -L 80:a:80",
		"ssh studio --user me uptime --x":         "ssh studio --user me -- uptime --x",
		"ssh studio -- -N":                        "ssh studio -- -N",
		"ssh doctor studio --json":                "ssh doctor studio --json",
		"ssh trust-host studio --fingerprint x":   "ssh trust-host studio --fingerprint x",
		"send exec studio":                        "send exec studio",
	} {
		got := markRemoteCommand(newRootCommand(), strings.Fields(typed))
		if !slices.Equal(got, strings.Fields(want)) {
			t.Errorf("%q: %q, want %q", typed, got, want)
		}
	}
}

// A configured default must not become part of the remote command.
func TestDefaultsStayBeforeTheRemoteCommand(t *testing.T) {
	doc := preferences.Document{Defaults: map[string]map[string]string{"exec": {"timeout": "1m"}}}
	got, err := explainPreferences(newRootCommand(), doc, strings.Fields("exec studio ls -la"))
	if want := strings.Fields("exec studio --timeout=1m -- ls -la"); err != nil || !slices.Equal(got.Arguments, want) {
		t.Fatalf("%q, %v; want %q", got.Arguments, err, want)
	}
}
