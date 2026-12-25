package main

import (
	"strings"
	"testing"
)

// --yes goes with every pb update, which can ask before it ends connections (TestUpdateAsksOnlyWhenItEndsConnections);
// it has no short form. --force says it only matters with --from.
func TestUpdateFlags(t *testing.T) {
	for _, args := range [][]string{{"--yes"}, {"--yes", "--from", "pb"}, {"--to-server-version", "--yes"}} {
		if err := updateCommand().ParseFlags(args); err != nil {
			t.Fatalf("pb update %v: %v", args, err)
		}
	}
	if err := updateCommand().ParseFlags([]string{"-y"}); err == nil {
		t.Fatal("pb update accepted -y")
	}
	force := updateCommand().Flags().Lookup("force")
	if force == nil || !strings.Contains(force.Usage, "with --from") || strings.Contains(force.Usage, "interruption") {
		t.Fatalf("--force help: %+v", force)
	}
}
