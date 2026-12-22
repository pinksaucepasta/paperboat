package main

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestUsageErrorShowsTheFailingCommandNotTheRootHelp(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
		want    string
	}{
		{[]string{"access", "machine"}, "pb access machine needs <machine>. For example: `pb access machine db --port 5432`", "pb access machine <machine> [flags]"},
		{[]string{"access", "machine", "laptop"}, "The command arguments are invalid.", "--port int"},
		{[]string{"ping", "a", "b"}, "The command arguments are invalid.", "pb ping <machine> [flags]"},
		{[]string{"resolve"}, "pb resolve needs <query>. For example: `pb resolve studio`", "pb resolve <query> [flags]"},
		{[]string{"approve"}, "pb approve needs <machine-id>. For example: `pb approve 01JABCDEF`", "pb approve <machine-id> [flags]"},
	} {
		var output bytes.Buffer
		code := run(context.Background(), append([]string{"--config", t.TempDir() + "/config.json"}, tc.args...), &output, &output)
		text := output.String()
		if code != 2 || !strings.Contains(text, tc.message) || !strings.Contains(text, tc.want) || strings.Contains(text, "Use your machines:") {
			t.Fatalf("%v: code=%d output=%q", tc.args, code, text)
		}
	}
}

// P-04: an unknown flag or subcommand word is named, with the command whose help lists the right ones; a flag's
// value and a stray positional argument (it may be a pasted secret) are never echoed.
func TestUsageErrorNamesTheUnknownFlagOrCommand(t *testing.T) {
	for _, tc := range []struct {
		args      []string
		want      string
		forbidden string
	}{
		{[]string{"exec", "box", "--pbg54-no-such-flag", "--", "true"}, "--pbg54-no-such-flag is not a flag of pb exec. Run `pb exec --help` to list them.", ""},
		{[]string{"machine", "list", "--nope=s3cret-value"}, "--nope is not a flag of pb machine list.", "s3cret-value"},
		{[]string{"machine", "list", "-Z"}, "-Z is not a flag of pb machine list.", ""},
		{[]string{"machine", "pbg54zz"}, "pbg54zz is not a command of pb machine. Run `pb machine --help` to list them.", ""},
		{[]string{"edge", "bogus"}, "bogus is not a command of pb edge.", ""},
		{[]string{"ping", "box", "--count", "abc-secret"}, "The value of --count is not valid. Run `pb ping --help` for its form.", "abc-secret"},
		{[]string{"ping", "box", "--count"}, "--count needs a value.", ""},
		{[]string{"machine", "list", "sk-pasted-token-value"}, "The command arguments are invalid.", "sk-pasted-token-value"},
		// A value pasted where a group expects a subcommand: tokens, mixed case, long or digit-heavy words stay unnamed.
		{[]string{"machine", "pbat_0123456789abcdef"}, "The command arguments are invalid.", "pbat_"},
		{[]string{"machine", "Xy7QpLmN2r"}, "The command arguments are invalid.", "Xy7QpLmN2r"},
		{[]string{"machine", "9f2ca1d0e4b7"}, "The command arguments are invalid.", "9f2ca1d0e4b7"},
		{[]string{"machine", "abcdefghijklmnopqrstuvwxyz"}, "The command arguments are invalid.", "abcdefghijklmnopqrstuvwxyz"},
		{[]string{"machine", "list", "--pbat_0123456789abcdef"}, "The command arguments are invalid.", "pbat_"},
		{[]string{"machine", "list", "--Xy7QpLmN2r"}, "The command arguments are invalid.", "Xy7QpLmN2r"},
	} {
		var output bytes.Buffer
		code := run(context.Background(), append([]string{"--config", t.TempDir() + "/config.json"}, tc.args...), &output, &output)
		text := output.String()
		if code != 2 || !strings.Contains(text, tc.want) || tc.forbidden != "" && strings.Contains(text, tc.forbidden) {
			t.Fatalf("%v: code=%d output=%q", tc.args, code, text)
		}
	}
}

// Without a terminal, a command that is missing something names it and shows an example that is accepted; it never
// answers only "The command arguments are invalid".
func TestMissingArgumentIsNamedWithAnExample(t *testing.T) {
	example := regexp.MustCompile("For example: `(pb [^`]+)`")
	for _, name := range []string{"send", "ssh", "connect", "preview", "exec", "tunnel create", "scp", "sftp", "rsync"} {
		var output bytes.Buffer
		code := run(t.Context(), append([]string{"--config", t.TempDir() + "/config.json"}, strings.Fields(name)...), &output, &output)
		if code != 2 || strings.Contains(output.String(), "arguments are invalid") || !strings.Contains(output.String(), "`pb "+name+" ") {
			t.Errorf("pb %s: code=%d output=%q", name, code, output.String())
		}
	}
	checked := 0
	var visit func(*cobra.Command)
	visit = func(command *cobra.Command) {
		if command.Hidden {
			return
		}
		for _, child := range command.Commands() {
			visit(child)
		}
		if command.Args == nil || missingOperand(command, nil) == nil {
			return
		}
		err := missingOperand(command, nil)
		if match := example.FindStringSubmatch(err.Error()); match == nil {
			t.Errorf("%s has no example: %v", command.CommandPath(), err)
		}
		if command.DisableFlagParsing || command.Name() == "ssh" || command.Name() == "exec" {
			return // these check their arguments when they run; the cases above cover them
		}
		command.SetContext(t.Context())
		if got := command.Args(command, nil); got == nil || !errors.Is(got, errUsage) || !example.MatchString(got.Error()) {
			t.Errorf("%s without arguments: %v", command.CommandPath(), got)
		}
		checked++
	}
	visit(newRootCommand())
	if checked < 80 {
		t.Fatalf("checked only %d commands", checked)
	}
}
