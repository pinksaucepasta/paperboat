package main

import (
	"strings"
	"testing"
)

// pb update asks one thing, whether to go to an older version (--to-server-version), which --yes answers. --force says it only
// matters with --from.
func TestUpdateFlags(t *testing.T) {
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
