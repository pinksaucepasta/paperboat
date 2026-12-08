//go:build linux

package main

import (
	"os"
	"strings"
	"testing"
)

// G-07 user mode: a non-root uninstall in a container said "Paperboat was completely removed." and left root's
// /usr/local/bin/pb. Uninstall must check for it before reporting success; ForegroundBinaryLeft's own test covers
// what it finds.
func TestUninstallFailsOverTheContainersRootBinary(t *testing.T) {
	source, err := os.ReadFile("uninstall_command.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	check := strings.Index(text, "hostruntimecmd.ForegroundBinaryLeft()")
	success := strings.Index(text, "platformUninstallSuccessMessage()")
	jsonSuccess := strings.Index(text, "uninstallJSONResult(hostname")
	if check < 0 || success < 0 || jsonSuccess < 0 || check > success || check > jsonSuccess {
		t.Fatal("uninstall no longer checks for the container's root-owned pb before reporting success")
	}
	if got := (uninstallCleanupError{err: uninstallStepFailure{name: uninstallSystemRuntimeStep, err: &os.PathError{Op: "remove", Path: "/usr/local/bin/pb", Err: os.ErrPermission}}}).Error(); !strings.Contains(got, "/usr/local/bin/pb") || !strings.Contains(got, "sudo pb uninstall") {
		t.Fatalf("message does not name the binary and the root retry: %q", got)
	}
}
