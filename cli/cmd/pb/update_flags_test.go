package main

import (
	"strings"
	"testing"
)

// pb update asks only before it goes to an older version, so --yes is refused without --to-server-version (D5); --force
// stays and says it only matters with --from.
func TestUpdateTakesYesOnlyWhereItAsks(t *testing.T) {
	for _, args := range [][]string{{"--yes"}, {"--yes", "--from", "pb"}} {
		command := updateCommand()
		command.SetArgs(args)
		command.SilenceErrors, command.SilenceUsage = true, true
		if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "--to-server-version") {
			t.Fatalf("pb update %v: %v", args, err)
		}
	}
	if err := updateCommand().ParseFlags([]string{"--to-server-version", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if err := updateCommand().ParseFlags([]string{"-y"}); err == nil {
		t.Fatal("pb update accepted -y")
	}
	force := updateCommand().Flags().Lookup("force")
	if force == nil || !strings.Contains(force.Usage, "with --from") || strings.Contains(force.Usage, "interruption") {
		t.Fatalf("--force help: %+v", force)
	}
}
