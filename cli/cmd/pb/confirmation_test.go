package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// confirmationTestCommand is one destructive command whose mutation body is the shared confirmation.
func confirmationTestCommand(args ...string) (*cobra.Command, *bytes.Buffer, *bytes.Buffer) {
	command := &cobra.Command{Use: "mutate", SilenceUsage: true, SilenceErrors: true, RunE: func(command *cobra.Command, _ []string) error {
		return confirmMutation(command, "scope", "Delete the test resource?")
	}}
	addYesFlag(command)
	command.Flags().Bool("json", false, "print JSON")
	command.SetIn(&bytes.Buffer{}) // never a terminal: the command cannot prompt in a test
	var output, errorsOutput bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&errorsOutput)
	command.SetArgs(args)
	return command, &output, &errorsOutput
}

func TestConfirmMutationYesProceeds(t *testing.T) {
	command, output, errorsOutput := confirmationTestCommand("--yes")
	if err := command.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("--yes did not proceed: %v", err)
	}
	if output.Len() != 0 || errorsOutput.Len() != 0 {
		t.Fatalf("--yes printed stdout=%q stderr=%q", output.String(), errorsOutput.String())
	}
}

func TestConfirmMutationWithoutTerminalNamesYes(t *testing.T) {
	command, output, errorsOutput := confirmationTestCommand()
	err := command.ExecuteContext(context.Background())
	exit, ok := err.(exitCodeError)
	if !ok || exit.code != 2 {
		t.Fatalf("error = %v, want exit code 2", err)
	}
	if output.Len() != 0 {
		t.Fatalf("stdout=%q, want nothing", output.String())
	}
	if got := errorsOutput.String(); got != "This changes resources and needs confirmation; run it again with --yes.\n" {
		t.Fatalf("stderr=%q", got)
	}
}

func TestConfirmMutationJSONReportsOneConfirmationErrorWithoutToken(t *testing.T) {
	command, output, errorsOutput := confirmationTestCommand("--json")
	err := command.ExecuteContext(context.Background())
	exit, ok := err.(exitCodeError)
	if !ok || exit.code != 2 {
		t.Fatalf("error = %v, want exit code 2", err)
	}
	if errorsOutput.Len() != 0 {
		t.Fatalf("stderr=%q, want nothing", errorsOutput.String())
	}
	text := strings.TrimSpace(output.String())
	if strings.Contains(text, "confirmation_token") || strings.Contains(text, `"data"`) {
		t.Fatalf("JSON exposed confirmation state: %s", text)
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	var envelope struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	if decoder.More() {
		t.Fatalf("JSON output has more than one value: %s", text)
	}
	if envelope.OK || envelope.Error.Code != "confirmation_required" || len(envelope.Data) != 0 || !strings.Contains(envelope.Error.Message, "--yes") {
		t.Fatalf("envelope=%+v raw=%s", envelope, text)
	}
}

func TestConfirmPermanentNeedsTheNameTyped(t *testing.T) {
	for name, tc := range map[string]struct {
		terminal bool
		args     []string
		input    string
		deletes  bool
		looked   bool
	}{
		"name typed":       {true, nil, "build box\n", true, true},
		"yes to it":        {true, nil, "y\n", false, true},
		"other name":       {true, nil, "build\n", false, true},
		"no terminal":      {false, nil, "build box\n", false, false},
		"json":             {true, []string{"--json"}, "build box\n", false, false},
		"--yes in scripts": {false, []string{"--yes"}, "", true, false},
	} {
		t.Run(name, func(t *testing.T) {
			previous := confirmInputIsTerminal
			confirmInputIsTerminal = func(*cobra.Command) bool { return tc.terminal }
			t.Cleanup(func() { confirmInputIsTerminal = previous })
			command, _, _ := confirmationTestCommand()
			if err := command.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			command.SetIn(strings.NewReader(tc.input))
			looked := false
			err := confirmPermanent(command, "Delete the build box?", func() (string, error) { looked = true; return "build box", nil })
			if (err == nil) != tc.deletes || looked != tc.looked {
				t.Fatalf("err=%v looked=%v", err, looked)
			}
		})
	}
}
