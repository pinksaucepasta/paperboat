//go:build darwin || linux

package hostruntimecmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// F26: a recipe install never asks for a password: without root or passwordless sudo it stops at once with what to
// do, and root runs privileged steps without sudo (minimal images have none).
func TestRecipeInstallNeverPromptsAndRootSkipsSudo(t *testing.T) {
	directory := t.TempDir()
	fake, prompted := filepath.Join(directory, "sudo"), filepath.Join(directory, "prompted")
	script := "#!/bin/sh\nfor a; do [ \"$a\" = -n ] && exit 1; done\n: > '" + prompted + "'\nexit 0\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	previous, previousRoot := sudoExecutable, runningAsRoot
	sudoExecutable, runningAsRoot = fake, func() bool { return false }
	t.Cleanup(func() { sudoExecutable, runningAsRoot = previous, previousRoot })
	err := RecipeInstallPreflight(t.Context())
	if !errors.Is(err, errRecipeNeedsRoot) {
		t.Fatalf("a recipe install without passwordless sudo: %v", err)
	}
	if _, statErr := os.Stat(prompted); statErr == nil {
		t.Fatal("the recipe preflight ran sudo without -n")
	}
	// The user sees the recipe text, not the interactive "run pair from a terminal" one (device check, rcp-l8).
	if message := (&installationStageError{Stage: "service_install", Cause: err}).Error(); message != recipeNeedsRootMessage {
		t.Fatalf("pairing message = %q", message)
	}
	runningAsRoot = func() bool { return true }
	if err := RecipeInstallPreflight(t.Context()); err != nil {
		t.Fatalf("root needs no approval: %v", err)
	}
	if command := sudoCommand(t.Context(), "--", "/usr/bin/env", "X=1"); command.Path != "/usr/bin/env" || strings.Join(command.Args[1:], " ") != "X=1" {
		t.Fatalf("root ran %v", command.Args)
	}
}
