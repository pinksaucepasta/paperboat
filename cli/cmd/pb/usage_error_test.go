package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestUsageErrorShowsTheFailingCommandNotTheRootHelp(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"access", "machine"}, "pb access machine <machine> [flags]"},
		{[]string{"access", "machine", "laptop"}, "--port int"},
		{[]string{"ping", "a", "b"}, "pb ping <machine> [flags]"},
		{[]string{"resolve"}, "pb resolve <query> [flags]"},
		{[]string{"approve"}, "pb approve <machine-id> [flags]"},
	} {
		var output bytes.Buffer
		code := run(context.Background(), append([]string{"--config", t.TempDir() + "/config.json"}, tc.args...), &output, &output)
		text := output.String()
		if code != 2 || !strings.Contains(text, "The command arguments are invalid.") || !strings.Contains(text, tc.want) || strings.Contains(text, "Available Commands:\n  access ") {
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
