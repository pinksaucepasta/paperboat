package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	"github.com/pinksaucepasta/paperboat/shared/prompt"
	"github.com/spf13/cobra"
)

func TestUpdateCutsNamesOnlyWhatIsOpen(t *testing.T) {
	for want, open := range map[string]localapi.OpenConnections{
		"": {},
		"This ends 1 pb ssh connection from this computer.":                           {SSH: 1},
		"This ends 2 private connections from this computer.":                         {Forwards: 2},
		"This ends 2 pb ssh connections and 1 private connection from this computer.": {SSH: 2, Forwards: 1},
	} {
		if got := updateCutsText(open); got != want {
			t.Errorf("%+v: %q, want %q", open, got, want)
		}
	}
}

// Only an update that ends something asks; --yes and a script go ahead and say what ends.
func TestUpdateAsksOnlyWhenItEndsConnections(t *testing.T) {
	const cuts = "This ends 1 pb ssh connection from this computer."
	original := confirmInputIsTerminal
	t.Cleanup(func() { confirmInputIsTerminal = original })
	for name, test := range map[string]struct {
		cuts, answer, want string
		terminal, yes      bool
		refused            bool
	}{
		"nothing open": {terminal: true},
		"agreed":       {cuts: cuts, terminal: true, answer: "y\n", want: cuts + " Update now? [y/N] "},
		"declined":     {cuts: cuts, terminal: true, answer: "\n", want: cuts + " Update now? [y/N] ", refused: true},
		"--yes":        {cuts: cuts, terminal: true, yes: true, want: cuts + "\n"},
		"a script":     {cuts: cuts, want: cuts + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			confirmInputIsTerminal = func(*cobra.Command) bool { return test.terminal }
			command := updateCommand()
			command.SetContext(t.Context())
			command.SetIn(strings.NewReader(test.answer))
			var shown bytes.Buffer
			command.SetErr(&shown)
			if test.yes {
				_ = command.Flags().Set("yes", "true")
			}
			err := confirmUpdateCuts(command, true, func(context.Context) string { return test.cuts })
			if errors.Is(err, prompt.ErrCanceled) != test.refused || !test.refused && err != nil || shown.String() != test.want {
				t.Fatalf("err=%v shown=%q, want %q", err, shown.String(), test.want)
			}
		})
	}
}
