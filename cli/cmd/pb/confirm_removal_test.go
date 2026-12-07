package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestConfirmRemovalAsksOnceAndNamesYesWithoutATerminal(t *testing.T) {
	for name, tc := range map[string]struct {
		terminal bool
		args     []string
		input    string
		wantErr  string
		prompted bool
	}{
		"yes skips":               {false, []string{"--yes"}, "", "", false},
		"old flags still confirm": {false, []string{"--confirmation", "UNINSTALL PAPERBOAT", "--hostname", "h"}, "", "", false},
		"empty old flag refused":  {false, []string{"--confirmation", "UNINSTALL PAPERBOAT", "--hostname", ""}, "", "needs --yes", false},
		"no terminal":             {false, nil, "y\n", "needs --yes", false},
		"json without yes":        {true, []string{"--json"}, "y\n", "needs --yes", false},
		"y removes":               {true, nil, "y\n", "", true},
		"yes removes":             {true, nil, "yes\n", "", true},
		"n keeps":                 {true, nil, "n\n", "Nothing was removed.", true},
		"empty keeps":             {true, nil, "\n", "Nothing was removed.", true},
	} {
		t.Run(name, func(t *testing.T) {
			previous := removalInputIsTerminal
			removalInputIsTerminal = func(*cobra.Command) bool { return tc.terminal }
			t.Cleanup(func() { removalInputIsTerminal = previous })
			command := &cobra.Command{Use: "uninstall"}
			addYesFlags(command, "remove without asking")
			command.Flags().Bool("json", false, "")
			if err := command.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			command.SetIn(strings.NewReader(tc.input))
			command.SetErr(&stderr)
			err := confirmRemoval(command, "Remove Paperboat from this computer?", "pb uninstall")
			if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(publicErrorText(err), tc.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
			if got := strings.Contains(stderr.String(), "[y/N]"); got != tc.prompted {
				t.Fatalf("prompted = %v: %q", got, stderr.String())
			}
		})
	}
}

func publicErrorText(err error) string {
	if usage, ok := err.(usageError); ok {
		return usage.publicMessage
	}
	return err.Error()
}
