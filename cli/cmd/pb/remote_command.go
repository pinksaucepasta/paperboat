package main

import (
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

// markRemoteCommand puts the -- that may be left out before what pb exec and pb ssh hand to the machine, so that its
// words and flags are the command's, as in ssh. pb's own flags end there: for pb ssh also at the first short option after the
// machine, which is OpenSSH's (that one has no long options).
func markRemoteCommand(root *cobra.Command, args []string) []string {
	at := preferenceCommandIndex(root, args)
	if at < 0 || args[at] != "exec" && args[at] != "ssh" {
		return args
	}
	command, _, err := root.Find(args[at : at+1])
	if err != nil {
		return args
	}
	command.InitDefaultHelpFlag()
	machine := false
	for i := at + 1; i < len(args); i++ {
		word := args[i]
		flag := strings.HasPrefix(word, "-")
		switch {
		case word == "--":
			return args
		case machine && (!flag || args[at] == "ssh" && !strings.HasPrefix(word, "--")):
			return slices.Insert(slices.Clone(args), i, "--")
		case flag:
			name := strings.TrimPrefix(word, "--")
			known := command.Flags().Lookup(name)
			if known == nil {
				known = command.InheritedFlags().Lookup(name)
			}
			if known != nil && known.NoOptDefVal == "" {
				i++ // its value
			}
		default:
			if sub, _, err := command.Find([]string{word}); err == nil && sub != command {
				return args // pb ssh doctor, pb ssh trust-host
			}
			machine = true
		}
	}
	return args
}
