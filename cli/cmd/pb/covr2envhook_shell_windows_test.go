//go:build windows

package main

import (
	"errors"
	"strings"
	"testing"
)

// envHookShell on Windows: powershell is the default and the only accepted
// shell; $SHELL is ignored, and every other name (bash, cmd, empty) is
// refused with the Windows-specific message naming cmd.exe's lack of a hook.
func TestCovR2EnvHookShellWindowsPowerShellOnly(t *testing.T) {
	t.Setenv("SHELL", "/usr/bin/bash")
	if got, err := envHookShell(nil); err != nil || got != "powershell" {
		t.Fatalf("no arg: got %q err %v, want powershell nil ($SHELL must be ignored)", got, err)
	}
	if got, err := envHookShell([]string{"powershell"}); err != nil || got != "powershell" {
		t.Fatalf("explicit powershell: got %q err %v", got, err)
	}

	const wantMsg = "only PowerShell has a hook: pb env hook powershell. cmd.exe cannot load values safely; run `pb env run -- <command>` there"
	for _, arg := range []string{"bash", "cmd", ""} {
		got, err := envHookShell([]string{arg})
		if got != "" || err == nil || !errors.Is(err, errUsage) || err.Error() != wantMsg || !strings.Contains(err.Error(), "cmd.exe") {
			t.Fatalf("arg %q: got %q err %v, want \"\" with usage error %q", arg, got, err, wantMsg)
		}
	}
}
