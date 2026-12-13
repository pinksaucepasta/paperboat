package main

import (
	"strings"
	"testing"
)

// pb update asks nothing, so --yes/-y are gone (D5); --force stays and says it only matters with --from.
func TestUpdateHasNoYesFlag(t *testing.T) {
	for _, flag := range []string{"--yes", "-y"} {
		if err := updateCommand().ParseFlags([]string{flag}); err == nil {
			t.Fatalf("pb update accepted %s", flag)
		}
	}
	force := updateCommand().Flags().Lookup("force")
	if force == nil || !strings.Contains(force.Usage, "with --from") || strings.Contains(force.Usage, "interruption") {
		t.Fatalf("--force help: %+v", force)
	}
}
